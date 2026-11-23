package sqlite_test

import (
	"testing"

	"github.com/baibeicha/flecta/db/drivertest"
)

func TestDriverContract(t *testing.T) {
	d := openDB(t)
	drivertest.Run(t, d)
}
