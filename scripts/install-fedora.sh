#!/usr/bin/env bash
# Installateur rapide pour Fedora Linux (Workstation GNOME & KDE Spin, x86_64 & aarch64).
set -euo pipefail

REPO="glime32/wa-viewonce-backup"
VERSION="${WA_VIEWONCE_VERSION:-v1.0.0}"
BIN_DIR="$HOME/.local/bin"
UNIT_DIR="$HOME/.config/systemd/user"
OUT_DIR="${WA_VIEWONCE_DIR:-$HOME/Pictures/WhatsApp-ViewOnce}"

ARCH="$(uname -m)"
case "$ARCH" in
	x86_64|amd64) GOARCH="amd64" ;;
	aarch64|arm64) GOARCH="arm64" ;;
	*) echo "Architecture non supportée : $ARCH" >&2; exit 1 ;;
esac

mkdir -p "$BIN_DIR" "$UNIT_DIR" "$OUT_DIR/tout"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

echo "=== Installation de wa-viewonce ($VERSION, linux-$GOARCH) ==="

# 1) Binaire : télécharge depuis la Release GitHub ou compile localement si on est dans le dépôt
if [ -f "$ROOT_DIR/dist/wa-viewonce-linux-$GOARCH" ]; then
	install -m 755 "$ROOT_DIR/dist/wa-viewonce-linux-$GOARCH" "$BIN_DIR/wa-viewonce"
elif [ -f "$ROOT_DIR/main.go" ] && command -v go >/dev/null 2>&1; then
	echo "Compilation locale Go (CGO_ENABLED=0)..."
	(cd "$ROOT_DIR" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/wa-viewonce" .)
else
	URL="https://github.com/$REPO/releases/download/$VERSION/wa-viewonce-linux-$GOARCH"
	echo "Téléchargement : $URL"
	curl -fsSL "$URL" -o "$BIN_DIR/wa-viewonce.tmp"
	chmod 755 "$BIN_DIR/wa-viewonce.tmp"
	mv -f "$BIN_DIR/wa-viewonce.tmp" "$BIN_DIR/wa-viewonce"
fi

# 2) Scripts utilitaires et service systemd utilisateur
install -m 755 "$ROOT_DIR/scripts/wa-viewonce-link"   "$BIN_DIR/wa-viewonce-link"
install -m 755 "$ROOT_DIR/scripts/wa-viewonce-notify" "$BIN_DIR/wa-viewonce-notify"
install -m 755 "$ROOT_DIR/scripts/wa-viewonce-open"   "$BIN_DIR/wa-viewonce-open"
install -m 644 "$ROOT_DIR/systemd/wa-viewonce.service" "$UNIT_DIR/wa-viewonce.service"

systemctl --user daemon-reload

# 3) Optionnel : hook de reconnexion rapide au réveil de veille (nécessite sudo)
if [ "${INSTALL_RESUME_HOOK:-1}" = "1" ] && [ -d /usr/lib/systemd/system-sleep ]; then
	echo ""
	read -r -p "Installer aussi le hook de reconnexion rapide au réveil de veille (demande sudo) ? [O/n] " ans || ans="n"
	if [ -z "$ans" ] || [[ "$ans" =~ ^[OoYy] ]]; then
		sudo install -o root -g root -m 755 "$ROOT_DIR/scripts/wa-viewonce-resume" /usr/lib/systemd/system-sleep/wa-viewonce-resume
		echo "Hook réveil de veille installé."
	fi
fi

echo ""
echo "=== Installation terminée ! ==="
echo "Dossier de sauvegarde : $OUT_DIR"
if ! echo ":$PATH:" | grep -q ":$BIN_DIR:"; then
	echo "Note : ajoute ~/.local/bin à ton PATH si besoin : export PATH=\"\$HOME/.local/bin:\$PATH\""
fi
echo ""
echo "Prochaine étape (une seule fois) : associe ton compte WhatsApp :"
echo "  - Par QR code       : wa-viewonce-link"
echo "  - Par code 8 car.   : wa-viewonce-link --code 33612345678"
