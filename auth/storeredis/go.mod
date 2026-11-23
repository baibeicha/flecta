module github.com/baibeicha/flecta/auth/storeredis

go 1.27

require (
	github.com/baibeicha/flecta/auth v0.0.0
	github.com/baibeicha/flecta/auth/oidc v0.0.0
	github.com/redis/go-redis/v9 v9.21.0
)

require (
	github.com/baibeicha/flecta v0.0.0-00010101000000-000000000000 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	go.uber.org/atomic v1.11.0 // indirect
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
)

replace github.com/baibeicha/flecta/auth => ../

replace github.com/baibeicha/flecta/auth/oidc => ../oidc

replace github.com/baibeicha/flecta => ../../
