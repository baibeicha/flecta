package trectacore

import (
	"reflect"
	"time"

	tc "github.com/baibeicha/trectacore"
)

const (
	defaultRingBufferSize = 1000
	defaultDialTimeout    = 10 * time.Second
	defaultIdleTimeout    = 90 * time.Second
)

// DefaultConfig returns trectacore's baseline production-safe configuration.
func DefaultConfig() *tc.Config {
	return tc.DefaultConfig()
}

func normalizeConfig(cfg *tc.Config) *tc.Config {
	if cfg == nil || reflect.ValueOf(*cfg).IsZero() {
		return tc.DefaultConfig()
	}

	out := *cfg
	if out.Version == 0 {
		out.Version = 1
	}
	if out.DefaultOutbound == "" && len(out.Outbounds) == 0 {
		out.Outbounds = []tc.OutboundConfig{{Name: "direct", Type: "direct"}}
		out.DefaultOutbound = "direct"
	}
	if out.RingBufferSize == 0 {
		out.RingBufferSize = defaultRingBufferSize
	}
	if out.DialTimeout == 0 {
		out.DialTimeout = defaultDialTimeout
	}
	if out.IdleTimeout == 0 {
		out.IdleTimeout = defaultIdleTimeout
	}
	return &out
}
