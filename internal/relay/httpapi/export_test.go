package httpapi

import (
	"net/http"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
)

// NewWithLoginCheck is New with check in place of the login's admin-token
// comparison, so tests can count or gate comparisons.
func NewWithLoginCheck(eng *engine.Engine, cfg *config.Config, opts Options, check func(string) bool) http.Handler {
	return newHandler(eng, cfg, opts, check)
}
