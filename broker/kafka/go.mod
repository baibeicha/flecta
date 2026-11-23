module github.com/baibeicha/flecta/broker/kafka

go 1.27

require (
	github.com/baibeicha/flecta v0.0.0
	github.com/twmb/franz-go v1.22.3
	github.com/twmb/franz-go/pkg/kfake v0.0.0-20261121001519-6c9b35e5d612
)

require (
	github.com/klauspost/compress v1.20.3 // indirect
	github.com/pierrec/lz4/v4 v4.1.33 // indirect
	github.com/twmb/franz-go/pkg/kmsg v1.15.1 // indirect
)

replace github.com/baibeicha/flecta => ../..
