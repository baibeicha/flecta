// Command flecta — CLI для скаффолдинга и диагностики проектов на flecta.
//
// Сборка: go build ./cmd/flecta
// Команды: new, gen, doctor, version (см. flecta help).
package main

import (
	"os"

	"github.com/baibeicha/flecta/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
