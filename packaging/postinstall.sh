#!/bin/sh
set -e
if ! getent group jnlp2html5 >/dev/null 2>&1; then
	groupadd --system jnlp2html5 2>/dev/null || addgroup -S jnlp2html5 2>/dev/null || true
fi
if ! id jnlp2html5 >/dev/null 2>&1; then
	useradd --system --gid jnlp2html5 --no-create-home --shell /usr/sbin/nologin jnlp2html5 2>/dev/null \
		|| adduser -S -G jnlp2html5 jnlp2html5 2>/dev/null || true
fi
exit 0
