package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"
)

// genUsage — справка по команде gen.
const genUsage = `usage: flecta gen <kind> [flags]

kinds:
  module <name>     create a module package: doc.go, <name>.go, <name>_test.go
  client            generate a typed HTTP client from an OpenAPI 3.x JSON document
  migration <name>  create the next migration file NNNN_<name>.sql

run "flecta gen <kind> -h" for the flags of a kind.
`

// runGen разбирает вид генерации и передаёт управление команде.
func runGen(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "flecta gen: a kind is required\n\n%s", genUsage)
		return exitUsage
	}
	switch args[0] {
	case "module":
		return runGenModule(args[1:], stdout, stderr)
	case "client":
		return runGenClient(args[1:], stdout, stderr)
	case "migration":
		return runGenMigration(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, genUsage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "flecta gen: unknown kind %q\n\n%s", args[0], genUsage)
		return exitUsage
	}
}

// flagSet — флаги gen-команды: булевы и строковые. Указатели заполняются при
// разборе, поэтому значения по умолчанию команда задаёт до вызова parseFlags.
type flagSet struct {
	bools   map[string]*bool
	strings map[string]*string
}

// parseFlags разбирает аргументы gen-команды. Поддерживаются --name value,
// --name=value, булевы --flag и --flag=false, а также -- как конец флагов.
// Позиционные аргументы возвращаются в порядке появления. При -h/--help
// разбор прекращается и help=true.
func parseFlags(args []string, set flagSet) (positional []string, help bool, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return append(positional, args[i+1:]...), false, nil
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}

		name, value, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if name == "h" || name == "help" {
			return nil, true, nil
		}
		if dst, ok := set.bools[name]; ok {
			if !hasValue {
				*dst = true
				continue
			}
			parsed, perr := strconv.ParseBool(value)
			if perr != nil {
				return nil, false, fmt.Errorf("flag --%s: %w", name, perr)
			}
			*dst = parsed
			continue
		}
		if dst, ok := set.strings[name]; ok {
			if !hasValue {
				if i+1 >= len(args) {
					return nil, false, fmt.Errorf("flag --%s requires a value", name)
				}
				i++
				value = args[i]
			}
			*dst = value
			continue
		}
		return nil, false, fmt.Errorf("unknown flag %q", arg)
	}
	return positional, false, nil
}

// onePositional требует ровно одно позиционное значение.
func onePositional(pos []string, subject string) (string, error) {
	switch len(pos) {
	case 0:
		return "", fmt.Errorf("%s is required", subject)
	case 1:
		return pos[0], nil
	default:
		return "", fmt.Errorf("expected one %s, got %d", subject, len(pos))
	}
}

// genUsageError печатает ошибку аргументов вместе со справкой команды.
func genUsageError(stderr io.Writer, command string, err error, help string) int {
	fmt.Fprintf(stderr, "flecta %s: %v\n\n%s", command, err, help)
	return exitUsage
}
