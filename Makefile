DATABASE_URL ?= postgres://oryn_desk:oryn_desk@localhost:15439/oryn_desk?sslmode=disable
export DATABASE_URL

.PHONY: up down migrate seed test run worker fmt vet build

up:
	docker compose -f docker-compose.local.yml up -d --wait

down:
	docker compose -f docker-compose.local.yml down

migrate:
	go run ./cmd/oryn-desk migrate

seed:
	go run ./cmd/oryn-desk seed

test:
	go vet ./... && go test -race -shuffle=on -count=1 ./...

run:
	go run ./cmd/oryn-desk serve

worker:
	go run ./cmd/oryn-desk worker

fmt:
	gofmt -w .

vet:
	go vet ./...

build:
	go build ./...
