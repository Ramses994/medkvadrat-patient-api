package otp

import (
	"context"
	"log/slog"
)

type DevChannel struct {
	Logger *slog.Logger
}

func (c DevChannel) Name() string { return "dev" }

func (c DevChannel) Send(ctx context.Context, patient Patient, code string) error {
	if c.Logger != nil {
		c.Logger.Info("otp dev send", "channel", "dev", "class", "dev_send")
	}
	_ = patient
	_ = code
	return nil
}
