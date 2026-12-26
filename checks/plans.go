package checks

import "time"

// goImage is golang:1.27.5.
const goImage = "golang@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a"

// GoPlan checks a Go repository. Modules come from the Go proxy only, with their
// checksums: "direct" would let a changed go.mod choose the host, and another
// toolchain would run a program the change has named.
func GoPlan(limit time.Duration) Plan {
	return Plan{
		Image: goImage,
		Fetch: "go mod download",
		Check: `test -z "$(gofmt -l .)" || { gofmt -d .; exit 1; }
export GOPROXY=off
go vet ./...
go test ./...`,
		Env: map[string]string{
			"GOTOOLCHAIN": "local", "GOPROXY": "https://proxy.golang.org", "GOFLAGS": "-mod=readonly -buildvcs=false",
			"GOCACHE": "/home/check/cache", "GOPATH": "/home/check/go",
		},
		Limit: limit,
	}
}

// Reviewed lists the repositories the engine can check. The others need more than
// a container without network, such as a cluster or a browser.
func Reviewed() map[string]Plan {
	return map[string]Plan{
		"devantler-tech/provider-healthchecks": GoPlan(20 * time.Minute),
		"devantler-tech/provider-umami":        GoPlan(20 * time.Minute),
	}
}
