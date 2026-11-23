module github.com/baibeicha/flecta/cache/cached

go 1.27

require (
	github.com/baibeicha/flecta v0.0.0
	github.com/baibeicha/flecta/db/qb v0.0.0
	github.com/baibeicha/flecta/db/sqlite v0.0.0 // только для тестов
)

require (
	github.com/Masterminds/squirrel v1.5.4 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/lann/builder v0.0.0-20180802200727-47ae307949d0 // indirect
	github.com/lann/ps v0.0.0-20150810152359-62de8c46ede0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/sys v0.49.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
	modernc.org/sqlite v1.63.0 // indirect
)

replace (
	github.com/baibeicha/flecta => ../..
	github.com/baibeicha/flecta/db/qb => ../../db/qb
	github.com/baibeicha/flecta/db/sqlite => ../../db/sqlite
)
