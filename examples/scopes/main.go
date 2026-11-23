// Пример: per-request scope.
//
// Audit — синглтон (один на приложение).
// RequestState и OrderService — scoped: по экземпляру на каждый scope.
package main

import (
	"context"
	"fmt"

	"github.com/baibeicha/flecta"
)

type RequestState struct {
	UserID string
}

func (s *RequestState) Init(context.Context) error {
	fmt.Println("  init RequestState")
	return nil
}

func (s *RequestState) Shutdown(context.Context) error {
	fmt.Printf("  shutdown RequestState(%s)\n", s.UserID)
	return nil
}

type Audit struct{}

func NewAudit() *Audit {
	fmt.Println("new Audit (singleton)")
	return &Audit{}
}

type OrderService struct {
	State *RequestState `inject:""`
	Audit *Audit        `inject:""`
}

func main() {
	app := flecta.New(
		flecta.Of(NewAudit),
		flecta.Of(func() *RequestState {
			fmt.Println("new RequestState")
			return &RequestState{}
		}, flecta.Scoped()),
		flecta.Auto[OrderService](flecta.Scoped()),
	)

	ctx := context.Background()
	if err := app.Build(ctx); err != nil {
		panic(err)
	}
	fmt.Println("app built: singletons constructed, scoped skipped")

	for _, user := range []string{"alice", "bob"} {
		fmt.Println("request:", user)
		scope := app.NewScope(ctx)

		state, err := scope.Resolve[*RequestState]()
		if err != nil {
			panic(err)
		}
		state.UserID = user

		svc, err := scope.Resolve[*OrderService]()
		if err != nil {
			panic(err)
		}
		fmt.Println("  OrderService sees:", svc.State.UserID)

		if err := scope.Close(ctx); err != nil {
			panic(err)
		}
	}

	if _, err := app.Container().Resolve[*RequestState](); err != nil {
		fmt.Println("container Resolve(*RequestState):", err)
	}
	_ = app.Close(ctx)
}
