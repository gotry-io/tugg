STATICCHECK := honnef.co/go/tools/cmd/staticcheck

.PHONY: check fmt vet lint test interrupted

check: fmt vet lint test

fmt:
	@test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; echo "run gofmt -w on these files"; exit 1; }

# The runner is a Linux program, and the rest runs on macOS too.
vet:
	GOOS=linux go vet ./...
	GOOS=darwin go vet ./...

lint:
	GOOS=linux "$$(go tool -n $(STATICCHECK))" ./...

# The tests of the Docker engine use the Docker of this machine, and say so if there is none.
test:
	go test -race ./...

# Shuts down a Docker inside Docker and cuts its power. Needs a container with all rights.
interrupted:
	TUGG_TEST_DOCKER_IMAGE=$${TUGG_TEST_DOCKER_IMAGE:-docker:29-dind} go test -count=1 -run TestInterrupted -v ./internal/engine/docker
