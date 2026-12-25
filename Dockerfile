FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /service .

FROM alpine:3.22
WORKDIR /app
COPY --from=build /service /app/service
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/app/service"]
