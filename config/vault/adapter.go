package vault

import (
	"context"
	"errors"

	"github.com/baibeicha/flecta/config"
)

// propsRoot — ключ, под которым секрет лежит в дереве config.Props. Вью
// отдаётся через Sub, поэтому ключи для пользователя — сами поля секрета.
const propsRoot = "secret"

// Props читает секрет и отдаёт вью config.Props на его поля.
//
// Это мост к кодеку config: значения конвертируются по типу запроса так же,
// как поля секций, — строки из Vault превращаются в time.Duration, int,
// config.Secret, срезы и мапы без ручного приведения:
//
//	props, err := client.Props(ctx, "apps/billing")
//	if err != nil {
//	    return err
//	}
//	dsn, err := props.Get[string]("dsn")
//	ttl, err := props.Get[time.Duration]("ttl")
//
// Плейсхолдеры в значениях не раскрываются: секрет — это уже значения.
func (c *Client) Props(ctx context.Context, path string) (*config.Props, error) {
	vals, err := c.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	return config.NewProps(map[string]any{propsRoot: vals}).Sub(propsRoot), nil
}

// Bind читает секрет и декодирует его поля в dst как config.Props.Bind:
// строгий JSON-декод, неизвестное поле в секрете Vault становится ошибкой.
// Default-теги и validate dst не применяются.
//
// Отличие от секций: строки не коэрцятся в числа и bool. Vault хранит KV как
// JSON, поэтому числа и булевы, которые нужны в dst, держите в Vault
// нативными (числом или bool), а строковое поле — строкой:
//
//	var cfg struct {
//	    DSN      string        `json:"dsn"`
//	    Password config.Secret `json:"password"`
//	    Timeout  time.Duration `json:"timeout"` // "2s" работает: свой декодер
//	}
//	if err := client.Bind(ctx, "apps/billing", &cfg); err != nil {
//	    return err
//	}
//
// Если в Vault всё лежит строками, читайте поля по одному через Props.Get —
// там конверсия есть: props.Get[int]("port") примет "5432".
func (c *Client) Bind(ctx context.Context, path string, dst any) error {
	if dst == nil {
		return errors.New("vault: bind: nil destination")
	}
	props, err := c.Props(ctx, path)
	if err != nil {
		return err
	}
	return props.Bind("", dst)
}
