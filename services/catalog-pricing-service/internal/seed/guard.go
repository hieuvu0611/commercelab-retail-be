package seed

import (
	"errors"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
)

func CheckAllowed(getenv func(string) string) error {
	if getenv(config.AppEnvVar) != config.ProductionEnv || getenv(config.SimulatedPaymentsSwitch) == "true" {
		return nil
	}
	return errors.New("demo catalogue and stock are refused in production unless " + config.SimulatedPaymentsSwitch + "=true")
}
