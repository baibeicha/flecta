module github.com/baibeicha/flecta/web/ratelimit/redis

go 1.27

require (
	github.com/baibeicha/flecta v0.0.0
	github.com/redis/go-redis/v9 v9.21.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	go.uber.org/atomic v1.11.0 // indirect
)

replace github.com/baibeicha/flecta => ../../..
