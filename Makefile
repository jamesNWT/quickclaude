BIN     := quickclaude
PREFIX  ?= $(HOME)/.local/bin

.PHONY: build install clean test

build:
	go build -o $(BIN) .

install: build
	mkdir -p $(PREFIX)
	cp $(BIN) $(PREFIX)/quickclaude
	ln -sf $(PREFIX)/quickclaude $(PREFIX)/qc

test:
	go test ./...

clean:
	rm -f $(BIN)
