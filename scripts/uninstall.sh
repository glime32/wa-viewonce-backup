#!/usr/bin/env bash
# Désinstallation propre de wa-viewonce (ne supprime PAS les photos sauvegardées).
set -euo pipefail

systemctl --user disable --now wa-viewonce.service 2>/dev/null || true
rm -f "$HOME/.config/systemd/user/wa-viewonce.service"
rm -f "$HOME/.local/bin/wa-viewonce" \
      "$HOME/.local/bin/wa-viewonce-link" \
      "$HOME/.local/bin/wa-viewonce-notify" \
      "$HOME/.local/bin/wa-viewonce-open"
systemctl --user daemon-reload 2>/dev/null || true

if [ -f /usr/lib/systemd/system-sleep/wa-viewonce-resume ]; then
	sudo rm -f /usr/lib/systemd/system-sleep/wa-viewonce-resume || true
fi

echo "Service et binaires désinstallés."
echo "Tes sauvegardes dans ~/Pictures/WhatsApp-ViewOnce et ta session ~/.local/state/wa-viewonce ont été conservées."
echo "Pour supprimer aussi la session WhatsApp locale : rm -rf ~/.local/state/wa-viewonce"
