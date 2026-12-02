#!/bin/bash
set -euo pipefail

if [ $# -ne 1 ] || [ "$1" = -h ]; then
    echo "Usage: $0 SOURCE" >&2
    echo "  SOURCE  Rancher registration URL, a local file, or - for stdin" >&2
    echo "Writes ./butane.yaml." >&2
    exit 2
fi

case $1 in
    http://*|https://*) reg=$(curl -fsSLk "$1") ;;
    *)                  reg=$(cat -- "$1") ;;
esac

grep -Eq '^[[:space:]]+url:[[:space:]]*https?://' <<<"$reg" ||
    { echo "error: $1 is not a Rancher registration file" >&2; exit 1; }

exec >butane.yaml
chmod 600 butane.yaml

cat <<'EOF'
version: 1.6.0
variant: fcos
passwd:
  users:
    - name: root
      password_hash: "$6$dkiCjuXvS8brdFUA$w1b4wSV.0wQ7BmZ7l/Be6fhqlk8CMEE8NQkhtaXIPjMTFw90JNYfI1lBhSoUILhmqupcmOp681FHIdvIZdbc90"
storage:
  files:
    - path: /etc/elemental/config.yaml
      mode: 0600
      contents:
        inline: |
EOF
sed 's/^/          /' <<<"$reg"
