#!/bin/bash
set -e
echo "[prerm] Parameter: $1, $2" >&2

SERVICE_NAME="opwatch"
    
# purge and remove will both be remove
case "$1" in
	upgrade)
		# Keep service state intact during upgrade; postinst handles restart
		;;
	remove)
		echo "[prerm] Stop and disable the service." >&2
		systemctl stop "${SERVICE_NAME}" 2>/dev/null || true
		systemctl disable "${SERVICE_NAME}" 2>/dev/null || true
		;;
esac
