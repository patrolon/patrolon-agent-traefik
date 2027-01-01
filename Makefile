AIR ?= $(shell go env GOPATH)/bin/air

.PHONY: dev fake

# Live reload with air. Variables are read from .env when the file exists.
dev:
	set -a; if [ -f .env ]; then . ./.env; fi; set +a; $(AIR)

# A made up Traefik API and metrics endpoint on 127.0.0.1:8099.
fake:
	go run ./src/cmd/faketraefik
