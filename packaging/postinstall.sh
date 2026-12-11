#!/bin/sh
set -e
if ! getent group javawsviewer >/dev/null 2>&1; then
	groupadd --system javawsviewer 2>/dev/null || addgroup -S javawsviewer 2>/dev/null || true
fi
if ! id javawsviewer >/dev/null 2>&1; then
	useradd --system --gid javawsviewer --no-create-home --shell /usr/sbin/nologin javawsviewer 2>/dev/null \
		|| adduser -S -G javawsviewer javawsviewer 2>/dev/null || true
fi
exit 0
