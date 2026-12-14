VERSION ?= 0.1.0
LDFLAGS := -s -w -X github.com/bhavik/aurum/internal/app.Version=$(VERSION)

.PHONY: build test install release clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o aurum .

test:
	go vet ./... && go test -count=1 ./...

install: build
	mkdir -p $(HOME)/.local/bin
	cp aurum $(HOME)/.local/bin/aurum
	chmod +x $(HOME)/.local/bin/aurum

# Static single binaries for each platform.
release:
	mkdir -p dist
	for t in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64; do \
		os=$${t%/*}; arch=$${t#*/}; ext=$$( [ $$os = windows ] && echo .exe ); \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o dist/aurum-$$os-$$arch$$ext . ; \
	done

clean:
	rm -rf aurum dist
