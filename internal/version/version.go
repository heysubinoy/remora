// Package version is set at build time:
//
//	go build -ldflags "-X github.com/heysubinoy/remora/internal/version.Version=v0.2.0"
package version

var (
	Version = "dev"
	Commit  = ""
)
