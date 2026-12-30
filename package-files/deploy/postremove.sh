#!/bin/bash
set -e
echo "[postrm] Parameter: $1, $2" >&2

SERVICE_NAME="opwatch"

if [ "$1" = "purge" ]; then
    echo "[postrm] purge: disable service and remove logs/configs" >&2
    # Ensure boot enablement symlink is removed even when purging after a prior remove
    systemctl disable "${SERVICE_NAME}.service" >/dev/null 2>&1 || true
    rm -f "/etc/systemd/system/multi-user.target.wants/${SERVICE_NAME}.service" || true
    # # Debian style: --system only deletes actual system users/groups (sanity check)
    # deluser --system opwatch \
    #     || echo "[postrm] WARNING: user opwatch kept (not a system user or still in use)." >&2
    # delgroup --system opwatch || true
    rm -f /var/log/opwatch/opwatch.log || true
    rm -rf /var/log/opwatch/ || true
    rm -rf /etc/opwatch || true
    # rm -rf /var/lib/opwatch || true
fi

systemctl daemon-reload || true
