module github.com/baibeicha/flecta/goatui

go 1.27

require (
	github.com/baibeicha/flecta v0.0.0
	github.com/baibeicha/goatui v0.0.0-20261007082407-321beb4df108
)

require golang.org/x/sys v0.50.0 // indirect

replace (
	github.com/baibeicha/flecta => ..
	github.com/baibeicha/goatui => ../../goatui
)
