# Builds one Go command: docker build --build-arg COMMAND=./apps/edge/cmd/edge
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY apps ./apps
COPY internal ./internal
COPY tools ./tools
ARG COMMAND
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app "${COMMAND}"

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]
