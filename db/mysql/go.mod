module github.com/baibeicha/flecta/db/mysql

go 1.27

require (
	github.com/baibeicha/flecta v0.0.0
	github.com/go-sql-driver/mysql v1.9.3
)

require filippo.io/edwards25519 v1.1.0 // indirect

replace github.com/baibeicha/flecta => ../..
