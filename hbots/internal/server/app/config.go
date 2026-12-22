// Package app is the sole HBots product assembly layer.
package app

import (
	"fmt"

	"github.com/SongZihuan/hbots/auth"
	"github.com/SongZihuan/hbots/botgate"
	"github.com/SongZihuan/hbots/cron"
	outhttp "github.com/SongZihuan/hbots/http"
	"github.com/SongZihuan/hbots/notify"
	"github.com/SongZihuan/hbots/secret"
	"github.com/SongZihuan/hbots/ticket"
)

type Config struct {
	Kernel           botgate.Config
	Auth             auth.Config
	SignKey          []byte
	Secret           secret.Config
	SecretNamespaces []string
	HTTP             outhttp.Config
	Notify           notify.Config
	Ticket           ticket.Config
	TicketEvents     ticket.EventSink
	Cron             cron.Config
}

func (c Config) Validate() error {
	for _, err := range []error{c.Kernel.Validate(), c.Auth.Validate(), c.Secret.Validate(), c.HTTP.Validate(), c.Notify.Validate(), c.Ticket.Validate(), c.Cron.Validate()} {
		if err != nil {
			return err
		}
	}
	if len(c.SignKey) == 0 {
		return fmt.Errorf("sign_key is required")
	}
	return nil
}

func (c Config) secretNamespaces() []string {
	if len(c.SecretNamespaces) == 0 {
		return []string{"secret"}
	}
	return c.SecretNamespaces
}
