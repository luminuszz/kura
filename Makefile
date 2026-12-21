BINARY := kura
INSTALL_DIR := $(HOME)/.local/bin

.PHONY: build install test vet clean

build:
	go build -o $(BINARY) ./cmd/kura

install: build
	install -m 755 $(BINARY) $(INSTALL_DIR)/$(BINARY)

test:
	go test -count=1 -race ./...

vet:
	go vet ./...

clean:
	rm -f $(BINARY)
