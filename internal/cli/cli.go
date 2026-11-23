// Package cli реализует командную строку flecta: скаффолдинг проектов,
// генерацию модулей, клиентов и миграций, проверку окружения и сведения о
// сборке.
//
// Пакет не тянет внешних модулей: кроме стандартной библиотеки он использует
// только stdlib-часть самого flecta (web/openapi/clientgen), поэтому бинарник
// CLI собирается отдельно от фреймворка.
package cli

import (
	"fmt"
	"io"
)

// Коды возврата Main.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

const usage = `flecta — scaffold, diagnose and version flecta services

usage:
  flecta <command> [flags]

commands:
  new <name>    create a service in <dir>/<name>
  gen <kind>    scaffold a module, an OpenAPI client or a migration
  doctor        check the Go toolchain and the workspace
  version       print build information

flags of new:
  --dir D        parent directory (default ".")
  --module PATH  module path for go.mod (default: project name)
  --local PATH   local flecta checkout used in a replace directive
  --force        write into a non-empty directory

kinds of gen:
  module <name>     module package: doc.go, <name>.go, <name>_test.go
  client            typed HTTP client from an OpenAPI 3.x JSON document
  migration <name>  next NNNN_<name>.sql migration file

run "flecta gen <kind> -h" for the flags of a kind.

exit codes:
  0 success, 1 failed check or command, 2 usage error
`

// Main выполняет один вызов CLI и возвращает код выхода процесса.
// Аргументы приходят без имени программы: os.Args[1:].
func Main(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}

	switch args[0] {
	case "version", "-v", "--version":
		fmt.Fprint(stdout, ReadVersion().String())
		return exitOK
	case "new":
		return runNew(args[1:], stdout, stderr)
	case "gen":
		return runGen(args[1:], stdout, stderr)
	case "doctor":
		if len(args) > 1 {
			fmt.Fprintf(stderr, "flecta doctor: unexpected argument %q\n", args[1])
			return exitUsage
		}
		if !NewDoctor(stdout).Run() {
			return exitError
		}
		return exitOK
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "flecta: unknown command %q\n\n%s", args[0], usage)
		return exitUsage
	}
}
