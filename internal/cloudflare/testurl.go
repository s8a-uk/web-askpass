//go:build askpw_test

package cloudflare

// Only a binary built with -tags askpw_test (the e2e tests) reads ASKPW_CLOUDFLARE_API_URL.
func init() { apiURLEnv = "ASKPW_CLOUDFLARE_API_URL" }
