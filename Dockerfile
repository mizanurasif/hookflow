# Two stages: build the binary in a big Go image, then copy only the

# ---- build stage ----
FROM golang:1.27-alpine AS build
WORKDIR /src

# Download dependencies first. Docker caches this layer, so it only runs
# again when go.mod or go.sum change, not on every code change.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# CGO_ENABLED=0: asks Go to build without cgo.For applications whose dependencies support a pure-Go build,
# this often produces a binary that is easier to run in minimal Linux images.

# -ldflags="-s -w": drop debug info, a smaller binary.
#This can reduce binary size by removing some debugging and symbol information.
#Use it when smaller production binaries are useful.
#For development or debugging builds, you may prefer keeping debugging information.

RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/hookflow ./cmd/api

# ---- run stage ----
# distroless/static: only what a static binary needs (CA certificates, timezone data).
# :nonroot runs as a normal user, not root, so a bug can do less damage.
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/hookflow /app/hookflow
# The API serves the demo UI from "web/index.html", relative to the working directory.
COPY web/ /app/web/

EXPOSE 8080
ENTRYPOINT ["/app/hookflow"]
