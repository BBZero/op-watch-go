#!/bin/bash
set -e

SERVICE_NAME="opwatch"
ACTION="$1"
OLD_VERSION="$2"

echo "[postinst] action=${ACTION}, old_version=${OLD_VERSION}" >&2

# Reload systemd to pick up new/changed service file
systemctl daemon-reload || true

if [ "${ACTION}" = "configure" ]; then
    echo "[postinst] Reload systemd..." >&2
    systemctl daemon-reload >/dev/null 2>&1 || true
    if [ -z "${OLD_VERSION}" ]; then
        # Fresh install: neither enable on boot nor start automatically
        # User should edit /etc/opwatch/watch.json first, then manually enable/start
        echo "[postinst] Please edit /etc/opwatch/watch.json, then run:" >&2
        echo "[postinst]   sudo systemctl enable --now ${SERVICE_NAME}" >&2
        echo "[postinst] or start without boot auto-start:" >&2
        echo "[postinst]   sudo systemctl start ${SERVICE_NAME}" >&2
    else
        # Restart only if the service is currently active or enabled
        if systemctl is-active --quiet "${SERVICE_NAME}" || systemctl is-enabled --quiet "${SERVICE_NAME}"; then
            systemctl restart "${SERVICE_NAME}" || true
            echo "[postinst] Upgrade from ${OLD_VERSION} and restart service." >&2
        else
            echo "[postinst] Upgrade from ${OLD_VERSION}; service is stopped/disabled and left stopped." >&2
        fi
    fi
fi