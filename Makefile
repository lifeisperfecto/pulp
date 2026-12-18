.PHONY: build clean

build:
	go build -o ./bin/pulpd ./cmd/pulpd

clean:
	rm -rf bin
