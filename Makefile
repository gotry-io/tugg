STATICCHECK := honnef.co/go/tools/cmd/staticcheck

RUNNERS := internal/payload/runners

.PHONY: build runners check fmt vet lint test inside random

# A release sets VERSION. Without it, tugg names the commit it was built from.
build: runners
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o tugg ./cmd/tugg

# The same source gives the same bytes, so a worker that has this runner is not sent it again.
runners:
	@for arch in arm64 amd64; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o $(RUNNERS)/$$arch ./cmd/tugg-runner && \
		gzip -9 -n -f $(RUNNERS)/$$arch || exit 1; \
	done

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

# Runs a Docker inside Docker: all the tests of an engine on a new installation, then a shutdown
# and a power cut. Needs a container with all rights.
inside:
	TUGG_TEST_DOCKER_IMAGE=$${TUGG_TEST_DOCKER_IMAGE:-docker:29-dind} go test -count=1 -run "TestInside|TestInterrupted" -v ./internal/engine/docker

# Does harm to tugg at random moments for five minutes, where make check does it for seconds.
random:
	TUGG_TEST_RANDOM=$${TUGG_TEST_RANDOM:-5m} go test -count=1 -timeout 30m -run TestAtRandom -v ./cmd/tugg
