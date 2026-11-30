#!/bin/sh
set -e

bin=${NEKOCODE_BIN:-}
if [ -z "$bin" ]; then
    if command -v nekocode-headless >/dev/null 2>&1; then
        bin=nekocode-headless
    elif command -v nekocode-tui >/dev/null 2>&1 || [ ! -d /opt/NekoCode/cmd/headless ]; then
        bin=nekocode-tui
    else
        bin=nekocode-headless
    fi
fi
if ! command -v "$bin" >/dev/null 2>&1; then
    case "$bin" in
        nekocode-headless|nekocode-tui|/usr/local/bin/nekocode-headless|/usr/local/bin/nekocode-tui)
            target=${bin##*-}
            if [ -d "/opt/NekoCode/cmd/$target" ]; then
                echo "[entrypoint] building nekocode-$target from /opt/NekoCode ..."
                (cd /opt/NekoCode && go build -buildvcs=false -o "/usr/local/bin/nekocode-$target" "./cmd/$target")
            else
                echo "[entrypoint] WARNING: 找不到 $bin 或 /opt/NekoCode/cmd/$target，会话将无法启动" >&2
            fi
            ;;
    esac
fi

exec nekodispatch "$@"
