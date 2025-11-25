package driver

import (
	"context"
	"crypto/ecdsa"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/log"

	"github.com/the-web3/dapplink-vrf/bindings"
	"github.com/the-web3/dapplink-vrf/txmgr"
)

var (
	// errMaxPriorityFeePerGasNotFound 表示找不到 eth_maxPriorityFeePerGas 方法的错误
	// 这个错误通常出现在不支持 EIP-1559 的旧版本以太坊节点上
	errMaxPriorityFeePerGasNotFound = errors.New(
		"Method eth_maxPriorityFeePerGas not found",
	)
	// FallbackGasTipCap 是回退的 Gas Tip Cap 值（1.5 Gwei）
	// 当节点不支持 EIP-1559 时，使用此值作为 GasTipCap
	FallbackGasTipCap = big.NewInt(1500000000)
)

// DriverEingineConfig 是驱动引擎的配置结构体
// 包含了与以太坊链和 VRF 合约交互所需的所有配置信息
type DriverEingineConfig struct {
	// ChainClient 是以太坊客户端连接
	// 用于与以太坊节点进行通信（查询状态、发送交易等）
	ChainClient *ethclient.Client

	// ChainId 是链ID，用于标识不同的以太坊网络
	// 例如：主网=1, Goerli=5, Sepolia=11155111, Holesky=17000
	ChainId *big.Int

	// DappLinkVrfAddress 是 DappLink VRF 合约的地址
	// 这是要交互的智能合约地址
	DappLinkVrfAddress common.Address

	// CallerAddress 是调用者地址（发送交易的地址）
	// 这个地址将作为交易的 from 字段
	CallerAddress common.Address

	// PrivateKey 是私钥，与 CallerAddress 一一对应
	// 用于对交易进行签名
	PrivateKey *ecdsa.PrivateKey

	// NumConfirmations 是交易确认数
	// 表示需要等待多少个区块确认后才认为交易成功
	// 例如：设置为 1 表示等待 1 个区块确认
	NumConfirmations uint64

	// SafeAbortNonceTooLowCount 是安全中止计数
	// 当 nonce 过低时，允许重试的次数
	// 超过此次数后，将安全地中止交易发送
	SafeAbortNonceTooLowCount uint64
}

// DriverEingine 是驱动引擎结构体
// 负责管理与 DappLink VRF 合约的所有交互操作
type DriverEingine struct {
	// Ctx 是上下文，用于控制操作的取消和超时
	Ctx context.Context

	// Cfg 是配置信息
	Cfg *DriverEingineConfig

	// DappLinkVrfContract 是绑定的合约实例
	// 提供了类型安全的方法来调用合约函数
	DappLinkVrfContract *bindings.DappLinkVRF

	DappLinkVrfManagerContract *bindings.DappLinkVRFManager

	// RawDappLinkVrfContract 是原始合约绑定
	// 用于低级操作，如直接构建交易数据
	RawDappLinkVrfContract *bind.BoundContract

	RawDappLinkVrfManagerContract *bind.BoundContract

	// DappLinkVrfContractAbi 是合约的 ABI（应用二进制接口）
	// 包含了合约的所有函数、事件和错误定义
	DappLinkVrfContractAbi *abi.ABI

	DappLinkVrfManagerContractAbi *abi.ABI

	// TxMgr 是交易管理器
	// 负责处理交易的发送、重试和确认等待
	TxMgr txmgr.TxManager

	// cancel 是取消函数
	// 用于取消正在进行的操作
	cancel func()

	// wg 是等待组，用于并发控制
	// 确保所有 goroutine 完成后再退出
	wg sync.WaitGroup
}

// NewDriverEingine 创建并初始化一个新的驱动引擎实例
//
// 参数:
//   - ctx: 上下文，用于控制操作的取消和超时
//   - cfg: 驱动引擎的配置信息
//
// 返回:
//   - *DriverEingine: 初始化好的驱动引擎实例
//   - error: 如果初始化失败，返回错误
//
// 功能:
//  1. 创建带超时的上下文（15秒）
//  2. 绑定 VRF 合约地址，创建合约实例
//  3. 解析合约 ABI，获取合约接口信息
//  4. 创建原始合约绑定，用于低级操作
//  5. 初始化交易管理器，配置重试和确认参数
//  6. 返回配置好的引擎实例
func NewDriverEingine(ctx context.Context, cfg *DriverEingineConfig) (*DriverEingine, error) {
	// 创建带超时的上下文，15秒后自动取消
	_, cancel := context.WithTimeout(ctx, time.Second*15)
	defer cancel()

	// 绑定 VRF 合约地址，创建类型安全的合约实例
	dappLinkVrfContract, err := bindings.NewDappLinkVRF(cfg.DappLinkVrfAddress, cfg.ChainClient)
	dappLinkVrfManaerContract, err := bindings.NewDappLinkVRFManager(cfg.DappLinkVrfAddress, cfg.ChainClient)
	if err != nil {
		log.Error("new dapplink vrf fail", "err", err)
		return nil, err
	}

	// 从元数据中解析 ABI JSON
	parsed, err := abi.JSON(strings.NewReader(bindings.DappLinkVRFMetaData.ABI))
	managerParsed, err := abi.JSON(strings.NewReader(bindings.DappLinkVRFManagerMetaData.ABI))
	if err != nil {
		log.Error("parsed abi fail", "err", err)
		return nil, err
	}

	// 获取合约 ABI 对象
	dappLinkVrfContractAbi, err := bindings.DappLinkVRFMetaData.GetAbi()
	dappLinkVrfManagerContractAbi, err := bindings.DappLinkVRFManagerMetaData.GetAbi()
	if err != nil {
		log.Error("get dapplink vrf meta data fail", "err", err)
		return nil, err
	}

	// 创建原始合约绑定，用于低级操作（如直接构建交易数据）
	rawDappLinkVrfContract := bind.NewBoundContract(cfg.DappLinkVrfAddress, parsed, cfg.ChainClient, cfg.ChainClient, cfg.ChainClient)
	rawDappLinkVrfManagerContract := bind.NewBoundContract(cfg.DappLinkVrfAddress, managerParsed, cfg.ChainClient, cfg.ChainClient, cfg.ChainClient)

	// 配置交易管理器
	txManagerConfig := txmgr.Config{
		ResubmissionTimeout:       time.Second * 5,               // 重提交超时时间：5秒
		ReceiptQueryInterval:      time.Second,                   // 回执查询间隔：1秒
		NumConfirmations:          cfg.NumConfirmations,          // 确认数：从配置中获取
		SafeAbortNonceTooLowCount: cfg.SafeAbortNonceTooLowCount, // 安全中止计数：从配置中获取
	}

	// 创建交易管理器实例
	txManager := txmgr.NewSimpleTxManager(txManagerConfig, cfg.ChainClient)

	// 返回初始化好的驱动引擎实例
	return &DriverEingine{
		Ctx:                           ctx,
		Cfg:                           cfg,
		DappLinkVrfContract:           dappLinkVrfContract,
		DappLinkVrfManagerContract:    dappLinkVrfManaerContract,
		RawDappLinkVrfContract:        rawDappLinkVrfContract,
		RawDappLinkVrfManagerContract: rawDappLinkVrfManagerContract,
		DappLinkVrfContractAbi:        dappLinkVrfContractAbi,
		DappLinkVrfManagerContractAbi: dappLinkVrfManagerContractAbi,
		TxMgr:                         txManager,
		cancel:                        cancel,
	}, nil
}

// UpdateGasPrice 更新交易的 Gas 价格
//
// 参数:
//   - ctx: 上下文，用于控制操作的取消和超时
//   - tx: 需要更新 Gas 价格的交易对象
//
// 返回:
//   - *types.Transaction: 更新后的交易对象
//   - error: 如果更新失败，返回错误
//
// 功能:
//  1. 使用私钥和链ID创建交易选项
//  2. 设置交易的 nonce（从原交易中获取）
//  3. 设置 NoSend=true（只构建交易，不发送）
//  4. 尝试使用原始交易数据构建新交易
//  5. 如果失败且是优先级费用错误，使用回退 GasTipCap 重试
//
// 使用场景:
//   - 在发送交易前动态更新 Gas 价格
//   - 处理不支持 EIP-1559 的节点
func (de *DriverEingine) UpdateGasPrice(ctx context.Context, tx *types.Transaction) (*types.Transaction, error) {
	var opts *bind.TransactOpts
	var err error

	// 使用私钥和链ID创建交易选项
	opts, err = bind.NewKeyedTransactorWithChainID(de.Cfg.PrivateKey, de.Cfg.ChainId)
	if err != nil {
		log.Error("new keyed transactor with chain id fail", "err", err)
		return nil, err
	}

	// 设置上下文和 nonce
	opts.Context = ctx
	opts.Nonce = new(big.Int).SetUint64(tx.Nonce()) // 使用原交易的 nonce
	opts.NoSend = true                              // 只构建交易，不发送

	// 尝试使用原始交易数据构建新交易
	// finalTx, err := de.RawDappLinkVrfContract.RawTransact(opts, tx.Data())
	finalTx, err := de.RawDappLinkVrfManagerContract.RawTransact(opts, tx.Data())
	switch {
	case err == nil:
		// 成功，返回更新后的交易
		return finalTx, nil

	case de.isMaxPriorityFeePerGasNotFoundError(err):
		// 节点不支持优先级费用，使用回退值
		log.Info("Don't support priority fee")
		opts.GasTipCap = FallbackGasTipCap
		return de.RawDappLinkVrfContract.RawTransact(opts, tx.Data())

	default:
		// 其他错误，直接返回
		return nil, err
	}
}

// SendTransaction 将交易发送到以太坊网络
//
// 参数:
//   - ctx: 上下文，用于控制操作的取消和超时
//   - tx: 要发送的交易对象
//
// 返回:
//   - error: 如果发送失败，返回错误；nil 表示成功
//
// 功能:
//
//	直接调用以太坊客户端的 SendTransaction 方法发送交易
func (de *DriverEingine) SendTransaction(ctx context.Context, tx *types.Transaction) error {
	return de.Cfg.ChainClient.SendTransaction(ctx, tx)
}

// isMaxPriorityFeePerGasNotFoundError 检查错误是否为"找不到 maxPriorityFeePerGas 方法"
//
// 参数:
//   - err: 要检查的错误对象
//
// 返回:
//   - bool: true 表示是该错误，false 表示不是
//
// 功能:
//
//	通过检查错误消息中是否包含特定字符串来判断错误类型
//
// 用途:
//
//	用于兼容不支持 EIP-1559 的旧版本以太坊节点
func (de *DriverEingine) isMaxPriorityFeePerGasNotFoundError(err error) bool {
	return strings.Contains(err.Error(), errMaxPriorityFeePerGasNotFound.Error())
}

// fulfillRandomWords 构建调用 fulfillRandomWords 合约方法的交易（私有方法）
//
// 参数:
//   - ctx: 上下文，用于控制操作的取消和超时
//   - requestId: 请求ID，对应合约中的随机数请求
//   - randomList: 随机数列表，要填充到合约中的随机数数组
//
// 返回:
//   - *types.Transaction: 构建好的交易对象（未发送）
//   - error: 如果构建失败，返回错误
//
// 功能:
//  1. 获取当前账户的 nonce
//  2. 使用私钥和链ID创建交易选项
//  3. 设置 nonce 和 NoSend=true
//  4. 调用合约的 FulfillRandomWords 方法构建交易
//  5. 如果失败且是优先级费用错误，使用回退 GasTipCap 重试
//
// 注意:
//
//	此方法只构建交易，不发送交易
func (de *DriverEingine) fulfillRandomWords(ctx context.Context, requestId *big.Int, randomList []*big.Int) (*types.Transaction, error) {
	// 获取当前账户的 nonce（交易序号）
	nonce, err := de.Cfg.ChainClient.NonceAt(ctx, de.Cfg.CallerAddress, nil)
	if err != nil {
		log.Error("get nonce error", "err", err)
		return nil, err
	}

	// 使用私钥和链ID创建交易选项
	opts, err := bind.NewKeyedTransactorWithChainID(de.Cfg.PrivateKey, de.Cfg.ChainId)
	if err != nil {
		log.Error("new keyed transactor with chain id fail", "err", err)
		return nil, err
	}

	// 设置上下文、nonce 和 NoSend
	opts.Context = ctx
	opts.Nonce = new(big.Int).SetUint64(nonce)
	opts.NoSend = true // 只构建交易，不发送

	// 调用合约的 FulfillRandomWords 方法构建交易
	//tx, err := de.DappLinkVrfContract.FulfillRandomWords(opts, requestId, randomList)
	tx, err := de.DappLinkVrfManagerContract.FulfillRandomWords(opts, requestId, randomList)
	switch {
	case err == nil:
		// 成功，返回交易
		return tx, nil

	case de.isMaxPriorityFeePerGasNotFoundError(err):
		// 节点不支持优先级费用，使用回退值重试
		log.Info("Don't support priority fee")
		opts.GasTipCap = FallbackGasTipCap
		return de.DappLinkVrfContract.FulfillRandomWords(opts, requestId, randomList)

	default:
		// 其他错误，直接返回
		return nil, err
	}
}

// FulfillRandomWords 完成随机数请求并等待确认（公共方法）
//
// 参数:
//   - requestId: 请求ID，对应合约中的随机数请求
//   - 这个 ID 应该与合约中 requestRandomWords 时生成的 ID 对应
//   - randomList: 随机数列表，要填充到合约中的随机数数组
//   - 这些随机数通常由链下服务生成，然后通过此方法提交到链上
//
// 返回:
//   - *types.Receipt: 交易回执，包含交易执行结果和日志
//   - error: 如果执行失败，返回错误
//
// 功能:
//  1. 调用 fulfillRandomWords 构建交易
//  2. 创建 Gas 价格更新函数
//  3. 使用交易管理器发送交易（包含重试逻辑）
//  4. 等待交易确认（等待 NumConfirmations 个区块）
//  5. 返回交易回执
//
// 工作流程:
//
//	FulfillRandomWords()
//	  ↓
//	fulfillRandomWords() - 构建交易
//	  ↓
//	TxMgr.Send() - 发送交易
//	  ├─ UpdateGasPrice() - 更新 Gas 价格
//	  ├─ SendTransaction() - 发送到网络
//	  └─ 等待确认（NumConfirmations 个区块）
//	  ↓
//	返回交易回执
//
// 使用场景:
//   - 当链下服务生成随机数后，调用此方法将随机数提交到链上合约
//   - 合约会验证随机数的有效性，然后更新请求状态
func (de *DriverEingine) FulfillRandomWords(requestId *big.Int, randomList []*big.Int) (*types.Receipt, error) {
	// 构建 fulfillRandomWords 交易
	tx, err := de.fulfillRandomWords(de.Ctx, requestId, randomList)
	if err != nil {
		log.Error("build request random words tx fail", "err", err)
		return nil, err
	}

	// 创建 Gas 价格更新函数
	// 交易管理器会在发送前调用此函数更新 Gas 价格
	updateGasPrice := func(ctx context.Context) (*types.Transaction, error) {
		return de.UpdateGasPrice(ctx, tx)
	}

	// 使用交易管理器发送交易
	// TxMgr.Send 会处理：
	//   - Gas 价格更新
	//   - 交易发送
	//   - 失败重试
	//   - 确认等待
	receipt, err := de.TxMgr.Send(de.Ctx, updateGasPrice, de.SendTransaction)
	if err != nil {
		log.Error("send tx fail", "err", err)
		return nil, err
	}

	// 返回交易回执
	return receipt, nil
}

func (de *DriverEingine) RequestRandomWords(requestId *big.Int, _numWords *big.Int) (*types.Receipt, error) {
	// 获取当前账户的 nonce（交易序号）
	nonce, err := de.Cfg.ChainClient.NonceAt(de.Ctx, de.Cfg.CallerAddress, nil)
	if err != nil {
		log.Error("get nonce error", "err", err)
		return nil, err
	}

	// 使用私钥和链ID创建交易选项
	opts, err := bind.NewKeyedTransactorWithChainID(de.Cfg.PrivateKey, de.Cfg.ChainId)
	if err != nil {
		log.Error("new keyed transactor with chain id fail", "err", err)
		return nil, err
	}

	// 设置上下文、nonce 和 NoSend
	opts.Context = de.Ctx
	opts.Nonce = new(big.Int).SetUint64(nonce)
	opts.NoSend = true // 只构建交易，不发送

	// 调用合约的 FulfillRandomWords 方法构建交易
	//tx, err := de.DappLinkVrfContract.FulfillRandomWords(opts, requestId, randomList)
	tx, err := de.DappLinkVrfManagerContract.RequestRandomWords(opts, requestId, _numWords)

	// 创建 Gas 价格更新函数
	// 交易管理器会在发送前调用此函数更新 Gas 价格
	updateGasPrice := func(ctx context.Context) (*types.Transaction, error) {
		return de.UpdateGasPrice(ctx, tx)
	}

	// 使用交易管理器发送交易
	// TxMgr.Send 会处理：
	//   - Gas 价格更新
	//   - 交易发送
	//   - 失败重试
	//   - 确认等待
	receipt, err := de.TxMgr.Send(de.Ctx, updateGasPrice, de.SendTransaction)
	if err != nil {
		log.Error("send tx fail", "err", err)
		return nil, err
	}

	// 返回交易回执
	return receipt, nil
}
