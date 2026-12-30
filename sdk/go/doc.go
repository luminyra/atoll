// Package atoll is the Go SDK of atoll: it creates sandboxes from templates,
// runs commands in them and moves files.
//
// The package is named atoll and its path ends in sdk, so import it by name:
//
//	import atoll "github.com/luminyra/atoll/sdk/go"
//
// Calls are repeated for a while when atoll does not answer, so that a
// restart of it goes unnoticed. That is safe: atoll knows a creation and the
// start of a command by their idempotency keys.
package atoll
