package platform

import (
	"time"

	"github.com/redis/go-redis/v9"
)

// NewValkey returns a client for the Valkey at addr. It does not connect
// until first use; readiness is checked by the /readyz endpoint.
func NewValkey(addr string) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr:         addr,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  2 * time.Second,
		WriteTimeout: 2 * time.Second,
	})
}
