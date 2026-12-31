//go:build !((linux && !android) || android || darwin || windows || freebsd || openbsd)

package i2p

import (
	"errors"
	"time"
)

// ErrUnsupportedPlatform is returned when attempting to start the embedded i2pd router
// on a platform whose native libi2pd archive is not yet built.
var ErrUnsupportedPlatform = errors.New("embedded i2p transport is only supported on Linux for now")

func Fingerprint() string {
	return "unsupported"
}

func ProviderVersion() string {
	return "i2pd (unsupported)"
}

func Supported() bool {
	return false
}

type ffiConfig struct {
	DataDir            string
	CertsDir           string
	PrivateKeys        []byte
	LocalPort          uint16
	InboundLength      int
	OutboundLength     int
	InboundQuantity    int
	OutboundQuantity   int
	EnableIPv4         bool
	EnableIPv6         bool
	EnableRelay        bool
	RelayBandwidthKBps int
	RelayShareRatio    int
	MaxTransitTunnels  uint32
	LogLevel           string
}

type ffiStream struct{}

func ffiStart(ffiConfig) error                    { return ErrUnsupportedPlatform }
func ffiStop()                                    {}
func ffiSetOnline(bool)                           {}
func ffiStatus() Stats                            { return Stats{} }
func ffiAccept(time.Duration) (*ffiStream, error) { return nil, ErrUnsupportedPlatform }
func ffiDial(string, uint16, time.Duration) (*ffiStream, error) {
	return nil, ErrUnsupportedPlatform
}
func (*ffiStream) Read([]byte, time.Duration) (int, error)  { return 0, ErrUnsupportedPlatform }
func (*ffiStream) Write([]byte, time.Duration) (int, error) { return 0, ErrUnsupportedPlatform }
func (*ffiStream) Close()                                   {}
func (*ffiStream) Free()                                    {}
func (*ffiStream) RemoteB32() string                        { return "" }
func ffiPopLog(time.Duration) (string, bool)                { return "", false }
func ffiValidatePrivateKeys([]byte) (string, error)         { return "", ErrUnsupportedPlatform }
