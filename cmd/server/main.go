// server は settlement を起動する。
package main

import (
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"
	settlementv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/settlement/v1"
	"github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/settlement/v1/settlementv1connect"
	"github.com/tsutsumi389/nakamise-service-kit/app"
	"github.com/tsutsumi389/nakamise-service-kit/config"
	kitevent "github.com/tsutsumi389/nakamise-service-kit/event"

	"github.com/tsutsumi389/nakamise-settlement/db"
	"github.com/tsutsumi389/nakamise-settlement/internal/adapter/event"
	"github.com/tsutsumi389/nakamise-settlement/internal/adapter/postgres"
	"github.com/tsutsumi389/nakamise-settlement/internal/adapter/rpc"
	"github.com/tsutsumi389/nakamise-settlement/internal/usecase"
)

func main() {
	app.Main("settlement", db.Migrations(), func(a *app.App) error {
		name, err := config.Require("OPERATOR_NAME")
		if err != nil {
			return err
		}
		window, err := time.ParseDuration(config.Get("RETURN_WINDOW", "336h"))
		if err != nil || window < 0 {
			return fmt.Errorf("RETURN_WINDOW が正しくありません: %q", config.Get("RETURN_WINDOW", ""))
		}
		return setup(a, window, &settlementv1.Operator{Name: name, RegistrationNumber: config.Get("OPERATOR_REGISTRATION_NUMBER", "")})
	})
}

// setup はAPI、イベントの処理、定期処理を組み立てる。
func setup(a *app.App, returnWindow time.Duration, operator *settlementv1.Operator) error {
	store := postgres.NewStore(a.DB, kitevent.NewOutbox(a.Name))
	closing := usecase.Close{Store: store, ReturnWindow: returnWindow, Log: a.Log}
	h := &rpc.Handler{
		Read: usecase.Read{Store: store, ReturnWindow: returnWindow}, Close: closing, Pay: usecase.Pay{Store: store}, Operator: operator,
	}
	a.Server.Handle(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return settlementv1connect.NewSettlementServiceHandler(h, opts...)
	})
	sub := kitevent.NewSubscriber(a.Name, a.DB, a.JS, a.Log)
	event.Subscribe(sub, store)
	a.Go(sub.Run)
	a.Go(closing.Run)
	return nil
}
