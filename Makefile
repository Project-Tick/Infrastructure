.PHONY: build web generate clean
build: web
	mkdir -p bin
	go build -trimpath -o bin/foreman ./cmd/foreman
web:
	cd web && npm ci && npm run build
generate:
	sqlc generate
clean:
	rm -rf bin web/dist
