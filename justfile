set dotenv-load := true

APP := "codeforge"
MAIN := "./cmd/codeforge"
DIST := "dist"
VERSION := env_var_or_default("VERSION", "dev")

default:
    @just --list

# Build the frontend with Bun; generated assets are embedded by Go.
frontend:
    cd web && bun install --frozen-lockfile && bun run check && bun run build
# Run the MCP server, loading .env first when present.
run: frontend
    go run {{MAIN}}

# Build a local binary.
build: frontend
    mkdir -p {{DIST}}
    go build -trimpath -ldflags "-s -w -X main.version={{VERSION}}" -o {{DIST}}/{{APP}} {{MAIN}}

# Run all tests.
test:
    go test ./...

# Format and test the repo.
check:
    gofmt -w $(git ls-files '*.go')
    go test ./...

# Build a release binary. Set VERSION=x.y.z to stamp a release version.
release: frontend test
    mkdir -p {{DIST}}
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version={{VERSION}}" -o {{DIST}}/{{APP}} {{MAIN}}

# Remove local build output.
clean:
    rm -rf {{DIST}}
