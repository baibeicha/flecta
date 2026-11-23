module github.com/baibeicha/flecta/auth/oidc

go 1.27

replace github.com/baibeicha/flecta => ../../

replace github.com/baibeicha/flecta/auth => ../

require (
	github.com/baibeicha/flecta v0.0.0-00010101000000-000000000000
	github.com/baibeicha/flecta/auth v0.0.0-00010101000000-000000000000
	github.com/coreos/go-oidc/v3 v3.21.0
	golang.org/x/oauth2 v0.38.0
)

require (
	github.com/go-jose/go-jose/v4 v4.1.4 // indirect
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
)
