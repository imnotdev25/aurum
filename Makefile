.PHONY: build test release clean

build:
	go build -trimpath -ldflags "-s -w" -o aurum .

test:
	go vet ./... && go test ./...

# Static single binaries for each platform.
release:
	for t in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64; do \
		os=$${t%/*}; arch=$${t#*/}; ext=$$( [ $$os = windows ] && echo .exe ); \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "-s -w" -o dist/aurum-$$os-$$arch$$ext . ; \
	done

clean:
	rm -rf aurum dist
