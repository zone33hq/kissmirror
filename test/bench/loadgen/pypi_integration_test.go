//go:build bench

package main

// pypi's row of the package formats' integration test
// (pkg_integration_test.go): the tiny profile of the unit tests, seeded,
// stormed and run against the real binary.
func init() { pkgIntegrations["pypi"] = pkgIntegration{profile: pypiTinyProfile} }
