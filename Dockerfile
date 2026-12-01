# syntax=docker/dockerfile:1
FROM golang:1.24 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /ludo ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /ludo /ludo
EXPOSE 8080
# No browser in a container, so do not try to open tabs.
ENV LUDO_OPEN_BROWSER=false
# The admin (pprof/expvar) listener stays on loopback inside the container.
ENTRYPOINT ["/ludo"]
