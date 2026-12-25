// Package deploycheck holds an offline consistency check of the deploy path:
// GitHub workflow -> SSH script -> docker compose -> Dockerfiles -> Makefile ->
// binary and its configuration names. It reads files only, never the network.
//
//	go test -count=1 -run TestDeployConsistency -v ./internal/deploycheck/
package deploycheck
