STATICCHECK := honnef.co/go/tools/cmd/staticcheck

RUNNERS := internal/payload/runners

.PHONY: build runners release check fmt vet lint test inside random

# A release sets VERSION. Without it, tugg names the commit it was built from.
build: runners
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o tugg ./cmd/tugg

# What tugg brings to its workers. The same source gives the same bytes, so a worker that has it is not sent
# it again.
runners:
	@for target in linux/arm64 linux/amd64 darwin/arm64; do \
		to=$(RUNNERS)/$${target%/*}-$${target#*/} && \
		CGO_ENABLED=0 GOOS=$${target%/*} GOARCH=$${target#*/} go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o $$to ./cmd/tugg-runner && \
		gzip -9 -n -f $$to || exit 1; \
	done
	@CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o $(RUNNERS)/virtual ./cmd/tugg-virtual && gzip -9 -n -f $(RUNNERS)/virtual

TARGETS ?= darwin/arm64 darwin/amd64 linux/arm64 linux/amd64
OUT ?= dist

# What a release offers: an archive for each system, their checksums, and the install script, which
# has the checksums too and fetches the archives from BASE.
release: runners
	@test -n "$(VERSION)" -a -n "$(BASE)" || { echo "usage: make release VERSION=0.1.0 BASE=https://tugg.example.com"; exit 1; }
	@mkdir -p $(OUT) && cp packaging/install.sh $(OUT)/install.sh.part && : > $(OUT)/SHA256SUMS
	@packaging/licenses.sh > $(OUT)/LICENSES.txt
	@for target in $(TARGETS); do \
		os=$${target%/*} arch=$${target#*/} name=tugg-$(VERSION)-$${target%/*}-$${target#*/}.tar.gz && \
		mkdir -p $(OUT)/$$os-$$arch && \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(OUT)/$$os-$$arch/tugg ./cmd/tugg && \
		tar -czf $(OUT)/$$name -C $(OUT)/$$os-$$arch tugg -C $(CURDIR) LICENSE -C $(OUT) LICENSES.txt && \
		sum=$$(shasum -a 256 $(OUT)/$$name | cut -d ' ' -f 1) && \
		key=SHA256_$$(echo $${os}_$$arch | tr a-z A-Z) && \
		sed "s|@$$key@|$$sum|" $(OUT)/install.sh.part > $(OUT)/install.sh.next && mv $(OUT)/install.sh.next $(OUT)/install.sh.part && \
		echo "$$sum  $$name" | tee -a $(OUT)/SHA256SUMS || exit 1; \
	done
	@sed -e 's|@SHA256_[A-Z0-9_]*@||' -e 's|@VERSION@|$(VERSION)|' -e 's|@BASE@|$(BASE)|' $(OUT)/install.sh.part > $(OUT)/install.sh && rm $(OUT)/install.sh.part
	@cd $(OUT) && shasum -a 256 install.sh >> SHA256SUMS

check: runners fmt vet lint test

fmt:
	@test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; echo "run gofmt -w on these files"; exit 1; }

# Some files are only for Linux, and some only for a Mac.
vet:
	GOOS=linux go vet ./...
	GOOS=darwin GOARCH=arm64 go vet ./...

lint:
	GOOS=linux "$$(go tool -n $(STATICCHECK))" ./...
	GOOS=darwin GOARCH=arm64 "$$(go tool -n $(STATICCHECK))" ./internal/runner ./internal/macos ./internal/engine/... ./internal/virtual/... ./internal/vz ./cmd/tugg-runner ./cmd/tugg-virtual

# Without a Docker or a Mac, the tests that need one are skipped. A result has to say so, or it would
# claim more than was tested. go test itself shows it only among all the rest.
test: runners
	@{ go test -race -v ./... 2>&1; echo "exit $$?"; } | awk ' \
		/^exit [0-9]+$$/ { code = $$2; done = 1; next } \
		{ text = text $$0 "\n" } \
		/^=== (RUN|CONT|NAME) / { now = $$3 } \
		/^ +[a-z_]+\.go:[0-9]+: / { reason = $$0; sub(/^[^:]*:[0-9]+: /, "", reason); why[now] = reason } \
		/^ *--- SKIP: / { skipped = skipped "  " $$3 ": " why[$$3] "\n" } \
		/^FAIL\t/ { printf "%s", text; text = "" } \
		/^ok  \t/ { print; text = "" } \
		/no test files\]$$/ { text = "" } \
		END { if (code) printf "%s", text; if (skipped) printf "Skipped, so not tested here:\n%s", skipped; exit done ? code : 1 }'

# Runs a Docker inside Docker: all the tests of an engine on a new installation, then a shutdown
# and a power cut. Needs a container with all rights.
inside:
	TUGG_TEST_DOCKER_IMAGE=$${TUGG_TEST_DOCKER_IMAGE:-docker:29-dind} go test -count=1 -run "TestInside|TestInterrupted" -v ./internal/engine/docker

# Does harm to tugg at random moments for five minutes, where make check does it for seconds.
random: runners
	TUGG_TEST_RANDOM=$${TUGG_TEST_RANDOM:-5m} go test -count=1 -timeout 30m -run TestAtRandom -v ./cmd/tugg
