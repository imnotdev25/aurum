#!/usr/bin/env bash
set -euo pipefail

REPO="imnotdev25/aurum"
INSTALL_DIR="${AURUM_INSTALL_DIR:-$HOME/.local/bin}"
VERSION="${AURUM_VERSION:-latest}"
WITH_COMPLETIONS=1
FROM_SOURCE=0

for arg in "$@"; do
  case "$arg" in
    --from-source) FROM_SOURCE=1 ;;
    --no-completions) WITH_COMPLETIONS=0 ;;
    --dir=*) INSTALL_DIR="${arg#*=}" ;;
    --version=*) VERSION="${arg#*=}" ;;
    -h|--help)
      cat <<'EOF'
aurum installer

Usage:
  curl -fsSL https://raw.githubusercontent.com/imnotdev25/aurum/master/install.sh | bash
  ./install.sh [--dir=/usr/local/bin] [--version=v0.1.0] [--from-source] [--no-completions]
EOF
      exit 0
      ;;
  esac
done

GOLD='\033[38;5;220m'
AMBER='\033[38;5;178m'
CYAN='\033[36m'
GREEN='\033[32m'
DIM='\033[2m'
RESET='\033[0m'
if [[ ! -t 1 || -n "${NO_COLOR:-}" ]]; then
  GOLD=''; AMBER=''; CYAN=''; GREEN=''; DIM=''; RESET=''
fi

printf "${GOLD}   ◇    ₇₉Au · aurum installer${RESET}\n"
printf "${AMBER}  ╱│╲   single binary · minimal tokens · MCP + ACP${RESET}\n"
printf "${GOLD} ◇─┴─◇  normal · code · research · autonomous loops${RESET}\n\n"

UNAME_OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
UNAME_ARCH="$(uname -m)"

case "$UNAME_OS" in
  darwin) OS="darwin" ;;
  linux)  OS="linux" ;;
  *)
    echo "Unsupported OS: $UNAME_OS" >&2
    exit 1
    ;;
esac

case "$UNAME_ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "Unsupported architecture: $UNAME_ARCH" >&2
    exit 1
    ;;
esac

ASSET="aurum-${OS}-${ARCH}"
mkdir -p "$INSTALL_DIR"
TARGET="$INSTALL_DIR/aurum"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

downloaded=0
if [[ "$FROM_SOURCE" -eq 0 ]]; then
  if [[ "$VERSION" == "latest" ]]; then
    URL="https://github.com/${REPO}/releases/latest/download/${ASSET}"
  else
    [[ "$VERSION" == v* ]] || VERSION="v${VERSION}"
    URL="https://github.com/${REPO}/releases/download/${VERSION}/${ASSET}"
  fi
  printf "${DIM}→ downloading ${URL}${RESET}\n"
  if curl -fsSL -o "$TMP_DIR/aurum" "$URL" 2>/dev/null; then
    chmod +x "$TMP_DIR/aurum"
    mv "$TMP_DIR/aurum" "$TARGET"
    downloaded=1
  else
    printf "${AMBER}  release asset unavailable; falling back to Go source build...${RESET}\n"
  fi
fi

if [[ "$downloaded" -eq 0 ]]; then
  if ! command -v go >/dev/null 2>&1; then
    echo "Go toolchain is required when building from source (https://go.dev/dl/)." >&2
    exit 1
  fi
  if [[ -f "go.mod" ]] && grep -q "aurum" go.mod 2>/dev/null; then
    printf "${DIM}→ building from local repository checkout${RESET}\n"
    go build -trimpath -ldflags "-s -w" -o "$TARGET" .
  else
    printf "${DIM}→ cloning https://github.com/${REPO}.git${RESET}\n"
    git clone --depth 1 "https://github.com/${REPO}.git" "$TMP_DIR/src"
    (cd "$TMP_DIR/src" && go build -trimpath -ldflags "-s -w" -o "$TARGET" .)
  fi
fi

chmod +x "$TARGET"
printf "${GREEN}✓${RESET} installed ${CYAN}${TARGET}${RESET}\n"

if [[ "$WITH_COMPLETIONS" -eq 1 ]]; then
  SHELL_NAME="$(basename "${SHELL:-}")"
  case "$SHELL_NAME" in
    zsh)
      COMP_DIR="${HOME}/.zfunc"
      mkdir -p "$COMP_DIR"
      "$TARGET" completion zsh > "${COMP_DIR}/_aurum"
      printf "${GREEN}✓${RESET} zsh completions → ${DIM}${COMP_DIR}/_aurum${RESET}\n"
      ;;
    bash)
      COMP_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/bash-completion/completions"
      mkdir -p "$COMP_DIR"
      "$TARGET" completion bash > "${COMP_DIR}/aurum"
      printf "${GREEN}✓${RESET} bash completions → ${DIM}${COMP_DIR}/aurum${RESET}\n"
      ;;
    fish)
      COMP_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/fish/completions"
      mkdir -p "$COMP_DIR"
      "$TARGET" completion fish > "${COMP_DIR}/aurum.fish"
      printf "${GREEN}✓${RESET} fish completions → ${DIM}${COMP_DIR}/aurum.fish${RESET}\n"
      ;;
  esac
fi

if [[ ":${PATH}:" != *":${INSTALL_DIR}:"* ]]; then
  printf "\n${AMBER}Note:${RESET} add ${CYAN}${INSTALL_DIR}${RESET} to your PATH:\n"
  printf "  export PATH=\"%s:\$PATH\"\n" "$INSTALL_DIR"
fi

printf "\nRun ${CYAN}aurum${RESET} (REPL), ${CYAN}aurum doctor${RESET} (check setup), or ${CYAN}aurum mcp serve${RESET} (expose tools).\n"
