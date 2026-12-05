#!/usr/bin/env sh
set -eu

mkdir -p /data/colab /data/xdg/python_keyring /data/config/colab-cli
chmod 700 /data /data/colab /data/xdg /data/config

SETTINGS_FILE="/data/config/colab-cli/settings.json"
if [ ! -f "$SETTINGS_FILE" ]; then
  printf '{"enable_update_check": false}\n' > "$SETTINGS_FILE"
fi

exec /usr/local/bin/gpufleet "$@"
