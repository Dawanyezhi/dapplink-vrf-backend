package config

import "github.com/ethereum/go-ethereum/common"

const (
	//DappLinkVrf = "0x9BA23eDAdC4A8c4Ee896B736bCCBafe2A18da2D2"
	DappLinkVrf = "0x61c36a8d610163660E21a8b7359e1Cac0C9133e1"
)

var (
	DappLinkVrfAddr = common.HexToAddress(DappLinkVrf)
)
