//go:build !linux || android

package network

func defaultNetworkSpec() string {
	return "tor"
}
