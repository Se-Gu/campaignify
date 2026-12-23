// Package reliability is the end-to-end delivery suite (implementation plan
// W5-reliability, .claude/rules/delivery-reliability.md). Every test runs real
// Postgres, Valkey and River, the mock provider in-process, and three worker
// instances (three River clients) at once, then asserts what the provider
// received, not only what our own rows say.
//
// The suite holds only tests. Run it through `make test-go PKG=./test/reliability/...`.
package reliability
