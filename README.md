# wa-viewonce-backup

Démon Linux ultra-léger en Go (**~15 Mo RAM**, **0 % CPU au repos**, zéro navigateur, zéro émulateur Android) qui sauvegarde automatiquement les photos, vidéos et vocaux WhatsApp en **vue unique** dès leur réception, **sans jamais envoyer d'accusé « Vu »** ni apparaître « En ligne ».

Pensé et packagé pour **Fedora Linux** (Workstation GNOME & KDE Spin, `x86_64` et `arm64`), compatible avec toute distribution Linux sous `systemd`.

---

## Fonctionnalités

- **Instantané (~0,15 à 0,5 s)** : déchiffre et enregistre la photo dès sa réception serveur, souvent avant même la notification sur le téléphone.
- **Zéro « Vu » & mode invisible** : se déclare hors-ligne (`PresenceUnavailable`), n'appelle jamais `MarkRead` et n'ouvre jamais le média côté WhatsApp.
- **Ultra-léger** : binaire statique Go pur (`CGO_ENABLED=0`, ~15–20 Mo de RAM, 0 % CPU au repos, 0 dépendance système).
- **Classement propre & dédupliqué** :
  - Un sous-dossier par capture : `YYYY-MM-DD_HHhMM - Pseudo-Contact (NomDeBase) +33600000000/`
  - Un dossier global `tout/` utilisant des **liens durs** (hardlinks = 0 octet de disque en plus).
  - **Comparaison octet par octet** : si un même nom de fichier existe déjà, compare son contenu — même image = conservée intacte, image différente = suffixée `_2`, `_3`, etc. (jamais d'écrasement).
- **Notifications intelligentes (Fedora GNOME & KDE)** : affiche une notification bureau normalement, mais reste **totalement silencieux pendant un partage d'écran** (détection PipeWire `pw-dump` ScreenCast) ou en mode *Ne pas déranger*.
- **Réveil de veille** : reconnexion automatique rapide en ~2 s via `SIGUSR1` + rattrapage des vues uniques reçues hors-ligne.
- **Chronométrage milliseconde par milliseconde** dans `~/.local/state/wa-viewonce/wa-viewonce-timing.log`.

---

## Installation rapide sur Fedora

### Méthode 1 : Depuis la Release (recommandé, Go non requis)

Télécharge la dernière archive depuis l'onglet [**Releases**](https://github.com/glime32/wa-viewonce-backup/releases), ou directement en terminal :

```bash
git clone https://github.com/glime32/wa-viewonce-backup.git
cd wa-viewonce-backup
./scripts/install-fedora.sh
```

Le script télécharge le binaire statique précompilé depuis la Release (ou le compile si `go` est installé), installe le service `systemd --user` et les commandes dans `~/.local/bin/`.

### Association WhatsApp (une seule fois, ~30 secondes)

Choisis **l'une** des deux méthodes :

- **Par QR code :**
  ```bash
  wa-viewonce-link
  ```
  Sur ton téléphone : **WhatsApp → Menu (⋮) → Appareils connectés → Connecter un appareil** → scanne le QR code.

- **Par code à 8 caractères (sans caméra) :**
  ```bash
  wa-viewonce-link --code 33612345678
  ```
  *(remplace par ton numéro au format international sans `+`)*  
  Sur ton téléphone : **WhatsApp → Appareils connectés → Connecter un appareil → Associer avec un numéro de téléphone** → entre le code affiché.

Une fois validé, le service `wa-viewonce.service` démarre automatiquement et se relance à chaque démarrage du PC.

---

## Utilisation au quotidien

| Action | Commande |
|---|---|
| Ouvrir le dossier des vues uniques | `wa-viewonce-open` *(dossier par défaut : `~/Pictures/WhatsApp-ViewOnce`)* |
| Voir l'état et la RAM utilisée | `systemctl --user status wa-viewonce.service` |
| Voir les logs en direct | `tail -f ~/.local/state/wa-viewonce/wa-viewonce.log` |
| Voir les chronos détaillés (ms) | `tail -n 20 ~/.local/state/wa-viewonce/wa-viewonce-timing.log` |
| Réassocier un compte / appareil | `wa-viewonce-link --reset` *(ou `--reset --code 33...`)* |
| Changer le dossier de sortie | Modifier `ExecStart` dans `~/.config/systemd/user/wa-viewonce.service` avec `--out-dir /mon/dossier` puis `systemctl --user daemon-reload && systemctl --user restart wa-viewonce.service` |
| Désinstaller proprement | `./scripts/uninstall.sh` |

### Compiler soi-même depuis les sources (Fedora)

```bash
sudo dnf install -y golang
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o wa-viewonce .
go test -v ./...
```

---

## Sous le capot — Section Nerd

Cette section documente l'architecture complète, les pièges protocole rencontrés et pourquoi chaque détail compte.

### 1. Pourquoi un binaire Go natif au lieu de WhatsApp Web / Waydroid ?

Les approches classiques ont toutes un défaut majeur :
- **WhatsApp Web (Chromium/Electron)** : consomme 400–800 Mo de RAM et **ne reçoit plus les vues uniques** côté serveur Meta.
- **Émulateur Android / Waydroid** : fonctionne avec l'APK officiel, mais consomme ~800 Mo–2,5 Go de RAM en veille (ou 12–15 s de démarrage à froid).

`wa-viewonce` parle directement le **protocole binaire WhatsApp Multi-Appareil** via [`whatsmeow`](https://github.com/tulir/whatsmeow) :
- **Transport** : WebSocket TLS sur `wss://web.whatsapp.com/ws/chat` encapsulé dans **Noise Protocol (`Noise_XX_25519_AESGCM_SHA256`)**.
- **Sérialisation** : nœuds XMPP binaires compressés par dictionnaire de tokens (`WABinary`) + charges utiles **Protobuf** (`WAWebProtobufsE2E`).
- **Chiffrement E2EE** : **Signal Protocol** (X3DH + Double Ratchet + Sender Keys pour les groupes), stocké localement dans une base SQLite pure-Go (`modernc.org/sqlite`, zéro `cgo`, zéro dépendance `libsqlite3.so`).

---

### 2. Le mur de novembre 2026 (`view_once_unavailable_fanout`) et comment il a été résolu

Depuis fin 2026, Meta a durci la distribution (*fanout*) des médias **Vue unique** :
- Quand un appareil compagnon s'enregistre comme client **Web / Desktop** (`UserAgent.Platform = WEB`, `WebInfo = WEB_BROWSER`), les serveurs WhatsApp (et les clients expéditeurs) **retirent le bloc `<enc>` et la `media_key`** du message envoyé à ce compagnon.
- À la place, le démon ne reçoit qu'un nœud vide :
  ```xml
  <message id="..." from="...@lid">
    <unavailable type="view_once"/>
  </message>
  ```
- Conséquence : même si le client intercepte l'événement, **aucune clé de déchiffrement n'existe côté client** — impossible de télécharger le média ou même de le demander via *Placeholder Data Operation* (`PLACEHOLDER_MESSAGE_RESEND` renvoie `GENERAL_ERROR`).

#### Le piège des demi-mesures
Mettre uniquement `DeviceProps.PlatformType = ANDROID_PHONE` ne suffit **pas** :
- `whatsmeow` continue par défaut d'envoyer `ClientPayload.UserAgent.Platform = WEB`, `UserAgent.Device = "Desktop"` et `ClientPayload.WebInfo = {WebSubPlatform: WEB_BROWSER}`. WhatsApp classe quand même la session en client Web et continue d'envoyer `<unavailable type="view_once"/>`.
- À l'inverse, si on met de vraies versions Android dans `OsVersion` / `OsBuildNumber` (ex. `"15.0.0"`) via `store.SetOSInfo(...)`, la poignée de main d'appairage/login déclenche des rejets serveur (`stream:error 516` ou `401 location="cco"` quelques secondes après l'association).

#### Le profil compagnon Android hybride exact (vérifié en production)
Pour que WhatsApp reconnaisse l'appareil comme compagnon Android **et** garde une session persistante sans erreur `516`/`401`, il faut aligner **exactement** ces 6 paramètres avant l'enregistrement initial (`getRegistrationPayload`) et à chaque reconnexion (`getLoginPayload`) :

```go
osLabel := "Chrome"
store.DeviceProps.Os = &osLabel
store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_ANDROID_PHONE.Enum()
store.DeviceProps.Version = &waCompanionReg.DeviceProps_AppVersion{
    Primary: proto.Uint32(10), Secondary: proto.Uint32(15), Tertiary: proto.Uint32(7),
}
store.BaseClientPayload.UserAgent.Platform = waWa6.ClientPayload_UserAgent_ANDROID.Enum()
store.BaseClientPayload.UserAgent.Device = proto.String("Android")
store.BaseClientPayload.UserAgent.OsVersion = proto.String("0.1")       // Ne PAS remplacer par une version Android réelle !
store.BaseClientPayload.UserAgent.OsBuildNumber = proto.String("0.1")   // Évite stream:error 516 / 401 cco
store.BaseClientPayload.WebInfo = nil                                   // Obligatoire : absence totale du bloc WebInfo
```

Et lors de l'appairage (`--link` ou `--pair-phone`) :
- `client.QRClientType = whatsmeow.PairClientChrome` (`"1"`)
- `client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Android)")`

Avec cet ensemble exact, l'appareil apparaît comme **`Android (Chrome)`** dans *Appareils connectés*, reste connecté indéfiniment sans déconnexion `401`, et reçoit le vrai paquet chiffré Signal contenant la **`media_key` de 32 octets** + `direct_path` / `url` CDN.

> **Important :** WhatsApp fige la catégorie d'un appareil au moment de son **appairage initial**. Une ancienne session associée en mode Web ne recevra jamais les vues uniques tant qu'elle n'est pas réassociée (`wa-viewonce-link --reset`). De plus, WhatsApp ne renvoie jamais rétroactivement une vue unique envoyée *avant* l'appairage.

---

### 3. Chaîne cryptographique de réception & sauvegarde SANS « Vu »

```
Expéditeur ──(Signal E2EE + media_key 32B)──▶ Serveur Meta ──(Noise_XX WebSocket)──▶ wa-viewonce
                                                                                          │
  1. Déchiffrement Signal local (Double Ratchet) ──▶ Protobuf E2E                         │
  2. Déballage récursif (ev.IsViewOnce / ViewOnceMessageV2 / EphemeralMessage)            │
  3. En parallèle :                                                                       │
       ├─ Résolution expéditeur (LID ──▶ PN via whatsmeow_lid_map + whatsmeow_contacts)   │
       └─ HTTP GET sur mmg.whatsapp.net (blob .enc)                                       │
  4. Dérivation clés média par HKDF-SHA256(media_key, "WhatsApp Image Keys" / Video / Audio, 112 B)
       ├─ octets  0..15  : IV AES-256-CBC                                                 │
       ├─ octets 16..47  : Clé AES-256-CBC                                                │
       └─ octets 48..79  : Clé MAC HMAC-SHA256 (vérifiée sur IV || ciphertext)            │
  5. Déchiffrement AES-256-CBC + débourrage PKCS#7 ──▶ JPEG / MP4 / OGG en clair          │
  6. SHA-256 (déduplication .wa_seen.idx) + comparaison octet par octet (writeSafeCompare)│
  7. Écriture atomique (.tmp + fsync + rename) + lien dur dans tout/ (0 octet en plus)    │
  8. ZÉRO appel à MarkRead() / ZÉRO receipt "read" ou "played" ──▶ AUCUN « VU »           │
```

Un piège subtil dans `whatsmeow` : la bibliothèque déballe automatiquement `ViewOnceMessageV2` dans `ev.Message` et met le drapeau `ev.IsViewOnce = true` sur l'enveloppe d'événement tout en laissant parfois `ImageMessage.ViewOnce == nil`. `extractViewOnceFromEvent` vérifie donc à la fois `ev.IsViewOnce`, `ev.IsViewOnceV2`, `ev.IsViewOnceV2Extension` **et** `ev.RawMessage` de façon récursive (jusqu'à 6 niveaux, y compris dans les messages éphémères).

---

### 4. Optimisations performance, RAM et fiabilité

- **Empreinte mémoire (~15–20 Mo RAM)** :
  - `GOMEMLIMIT=40MiB` et `GOGC=30` dans l'unité `systemd`, plus `debug.FreeOSMemory()` après chaque sauvegarde et après les synchronisations hors-ligne.
  - Plafonds cgroup v2 `MemoryHigh=128M` / `MemoryMax=256M`, priorité basse `Nice=15` et `IOSchedulingClass=idle`.
- **SQLite rapide sans CGo** :
  - `modernc.org/sqlite` ouvert avec `journal_mode=WAL`, `synchronous=NORMAL`, `temp_store=MEMORY`, `cache_size=-4000`, `mmap_size=16777216` (~3 ms d'ouverture).
  - Auto-réparation intégrée (`checkAndHealDBIfNeeded`) : vérifie `PRAGMA quick_check` au démarrage ; en cas de corruption WAL, reconstruit une base saine en conservant `whatsmeow_device` + contacts et ré-envoie 812 pré-clés Signal fraîches (`UploadPreKeys`) sans avoir à réassocier.
- **Cache IP DNS + sessions TLS (`makeFastTransport`)** :
  - Branche un `*http.Transport` personnalisé sur `whatsmeow` (`SetTransport`) couvrant à la fois le WebSocket et les téléchargements CDN.
  - Met en cache les IP résolues (`dns-cache.json`, TTL 6 h) avec bascule automatique sur résolution DNS standard si une IP ne répond plus en 1,8 s + `tls.NewLRUClientSessionCache(16)`.
- **Parallélisme & sûreté disque** :
  - La résolution du nom de contact / LID / groupe s'exécute dans une goroutine **en parallèle** du téléchargement HTTP.
  - Écriture atomique (`tmp` → `fsync` → `rename`), comparaison octet par octet avant toute collision (`writeSafeCompare`), liens durs POSIX dans `tout/`.
- **Détection de partage d'écran Wayland / PipeWire** :
  - `wa-viewonce-notify` interroge `pw-dump` (natif sur Fedora) pour repérer tout nœud PipeWire `running` de type `Video/Source` / `ScreenCast` / `xdg-desktop-portal`, plus l'état *Ne pas déranger* GNOME (`gsettings`) et KDE (`qdbus6`).

---

### 5. Chronos réels mesurés (photo 4K `2160×3840`, ~1,3 Mo)

```text
OK sender="Alice-Martin (Alice) +33600000001" kind=photo size=1345064B
   | dl=397ms hash=1ms write=5ms TOTAL=404ms
```

- **RAM au repos** : `~15–20 Mo`
- **CPU au repos** : `0 %`
- **Latence totale réception → fichier sur disque** : **`~150 à 450 ms`** (selon la taille du média et le débit réseau).

---

## Confidentialité & sécurité

- **100 % local** : aucune télémétrie, aucun serveur tiers — uniquement la connexion directe chiffrée de bout en bout vers WhatsApp (`web.whatsapp.com` / `mmg.whatsapp.net`).
- La base de session `~/.local/state/wa-viewonce/session.db` est protégée en `chmod 600` (lisible uniquement par ton utilisateur Linux). **Ne partage jamais ce fichier.**
- Utilisation à titre personnel et éducatif. Respecte la vie privée de tes correspondants et les conditions d'utilisation de WhatsApp.

## Licence

MIT — voir [LICENSE](LICENSE).
