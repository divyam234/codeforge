set dotenv-load := true

APP := "codeforge-mcp"
MAIN := "./cmd/codeforge-mcp"
DIST := "dist"
VERSION := env_var_or_default("VERSION", "dev")

default:
    @just --list

# Run the MCP server, loading .env first when present.
run:
    go run {{MAIN}}

# Build a local binary.
build:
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
release: test
    mkdir -p {{DIST}}
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version={{VERSION}}" -o {{DIST}}/{{APP}} {{MAIN}}

# Remove local build output.
clean:
    rm -rf {{DIST}}
