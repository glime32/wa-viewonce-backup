package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata"

	_ "golang.org/x/crypto/x509roots/fallback"
	_ "modernc.org/sqlite"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWa6"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

const appVersion = "1.0.0"

var (
	seenMu   sync.Mutex
	seenHash = map[string]bool{}

	reconnMu sync.Mutex

	gOutDir       string
	gAllDir       string
	gSeenIdx      string
	gStateDir     string
	gDBPath       string
	gLogFile      string
	gTimingLog    string
	gNotifyHelper string
	gNoNotify     bool
	gSavedCnt     atomic.Int32

	dnsCacheMu   sync.RWMutex
	dnsCache     = map[string]dnsEntry{}
	dnsCachePath string
)

type dnsEntry struct {
	IP  string `json:"ip"`
	Exp int64  `json:"exp"`
}

func defaultPaths() (outDir, stateDir, notifyHelper string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	xdgState := os.Getenv("XDG_STATE_HOME")
	if xdgState == "" {
		xdgState = filepath.Join(home, ".local", "state")
	}
	outDir = filepath.Join(home, "Pictures", "WhatsApp-ViewOnce")
	stateDir = filepath.Join(xdgState, "wa-viewonce")
	notifyHelper = filepath.Join(home, ".local", "bin", "wa-viewonce-notify")
	return
}

func loadDNSCache(path string) {
	dnsCachePath = path
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var m map[string]dnsEntry
	if json.Unmarshal(b, &m) == nil {
		dnsCacheMu.Lock()
		dnsCache = m
		dnsCacheMu.Unlock()
	}
}

func saveDNSCacheEntry(host, ip string) {
	if dnsCachePath == "" || host == "" || ip == "" {
		return
	}
	now := time.Now().Unix()
	dnsCacheMu.Lock()
	if cur, ok := dnsCache[host]; ok && cur.IP == ip && cur.Exp-now > 3600 {
		dnsCacheMu.Unlock()
		return
	}
	dnsCache[host] = dnsEntry{IP: ip, Exp: now + 6*3600}
	b, err := json.Marshal(dnsCache)
	dnsCacheMu.Unlock()
	if err == nil {
		_ = writeAtomic(dnsCachePath, b)
	}
}

func makeFastTransport() *http.Transport {
	baseDialer := &net.Dialer{
		Timeout:   6 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	fastDialer := &net.Dialer{
		Timeout:   1800 * time.Millisecond,
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		TLSClientConfig: &tls.Config{
			ClientSessionCache: tls.NewLRUClientSessionCache(16),
		},
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 6 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil || net.ParseIP(host) != nil {
				return baseDialer.DialContext(ctx, network, addr)
			}
			now := time.Now().Unix()
			dnsCacheMu.RLock()
			ent, ok := dnsCache[host]
			dnsCacheMu.RUnlock()
			if ok && ent.IP != "" && ent.Exp > now {
				if conn, derr := fastDialer.DialContext(ctx, network, net.JoinHostPort(ent.IP, port)); derr == nil {
					return conn, nil
				}
			}
			conn, err := baseDialer.DialContext(ctx, network, addr)
			if err == nil && conn != nil {
				if ta, ok := conn.RemoteAddr().(*net.TCPAddr); ok && ta.IP != nil {
					ipStr := ta.IP.String()
					go saveDNSCacheEntry(host, ipStr)
				}
			}
			return conn, err
		},
	}
}

func logLine(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	ts := time.Now().Format("2006-01-02 15:04:05")
	line := fmt.Sprintf("[%s] [wa-viewonce] %s\n", ts, msg)
	fmt.Print(line)
	if gLogFile != "" {
		if f, err := os.OpenFile(gLogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
		}
	}
}

func logTiming(format string, args ...any) {
	if gTimingLog == "" {
		return
	}
	msg := fmt.Sprintf(format, args...)
	ts := time.Now().Format("2006-01-02 15:04:05.000")
	line := fmt.Sprintf("[%s] %s\n", ts, msg)
	if f, err := os.OpenFile(gTimingLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
}

type fileWarnLogger struct {
	mod string
}

func (l fileWarnLogger) Warnf(msg string, args ...any)  { logLine("[%s WARN] "+msg, append([]any{l.mod}, args...)...) }
func (l fileWarnLogger) Errorf(msg string, args ...any) { logLine("[%s ERR] "+msg, append([]any{l.mod}, args...)...) }
func (l fileWarnLogger) Infof(string, ...any)           {}
func (l fileWarnLogger) Debugf(string, ...any)          {}
func (l fileWarnLogger) Sub(mod string) waLog.Logger    { return fileWarnLogger{mod: l.mod + "/" + mod} }

func loadSeen() {
	f, err := os.Open(gSeenIdx)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		h := strings.TrimSpace(sc.Text())
		if h != "" {
			seenHash[h] = true
		}
	}
}

func markSeen(hash string) bool {
	seenMu.Lock()
	defer seenMu.Unlock()
	if seenHash[hash] {
		return false
	}
	seenHash[hash] = true
	if f, err := os.OpenFile(gSeenIdx, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
		_, _ = fmt.Fprintln(f, hash)
		_ = f.Close()
	}
	return true
}

func sanitizeName(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	prevSpace := false
	for _, r := range s {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\n', '\r', '\t':
			if !prevSpace && b.Len() > 0 {
				b.WriteRune('_')
				prevSpace = true
			}
		case ' ':
			if !prevSpace && b.Len() > 0 {
				b.WriteRune(' ')
				prevSpace = true
			}
		default:
			if r >= 0x20 && r != 0x7f {
				b.WriteRune(r)
				prevSpace = false
			}
		}
	}
	out := strings.Trim(b.String(), " _.")
	if out == "" {
		return "inconnu"
	}
	if len(out) > 120 {
		out = out[:120]
	}
	return out
}

func toDashSlug(s string) string {
	clean := sanitizeName(s)
	if clean == "inconnu" && strings.TrimSpace(s) == "" {
		return ""
	}
	return strings.Join(strings.Fields(clean), "-")
}

// formatSenderLabel génère : <pseudo-avec-tirets> (<nom de base>) <numéro>
// Ex. : Jean-Dupont (Jean) +33600000000
func formatSenderLabel(contactName, pushName, phone, groupName string) string {
	contactName = strings.TrimSpace(contactName)
	pushName = strings.TrimSpace(pushName)
	phone = strings.TrimSpace(phone)
	if phone != "" && !strings.HasPrefix(phone, "+") {
		phone = "+" + phone
	}

	var parts []string
	if contactName != "" {
		parts = append(parts, toDashSlug(contactName))
		if pushName != "" && !strings.EqualFold(contactName, pushName) {
			parts = append(parts, "("+sanitizeName(pushName)+")")
		}
	} else if pushName != "" {
		parts = append(parts, toDashSlug(pushName))
	}
	if phone != "" {
		parts = append(parts, phone)
	}

	label := strings.Join(parts, " ")
	if label == "" {
		label = "inconnu"
	}
	if groupName = strings.TrimSpace(groupName); groupName != "" {
		label = fmt.Sprintf("%s - %s", toDashSlug(groupName), label)
	}
	return sanitizeName(label)
}

func unwrapViewOnceRec(msg *waE2E.Message, explicitVO bool, depth int) (whatsmeow.DownloadableMessage, string, string, string) {
	if msg == nil || depth > 6 {
		return nil, "", "", ""
	}
	if inner := msg.GetEphemeralMessage().GetMessage(); inner != nil {
		if m, k, mt, c := unwrapViewOnceRec(inner, explicitVO, depth+1); m != nil {
			return m, k, mt, c
		}
	}
	if inner := msg.GetViewOnceMessage().GetMessage(); inner != nil {
		if m, k, mt, c := unwrapViewOnceRec(inner, true, depth+1); m != nil {
			return m, k, mt, c
		}
	}
	if inner := msg.GetViewOnceMessageV2().GetMessage(); inner != nil {
		if m, k, mt, c := unwrapViewOnceRec(inner, true, depth+1); m != nil {
			return m, k, mt, c
		}
	}
	if inner := msg.GetViewOnceMessageV2Extension().GetMessage(); inner != nil {
		if m, k, mt, c := unwrapViewOnceRec(inner, true, depth+1); m != nil {
			return m, k, mt, c
		}
	}
	if inner := msg.GetDocumentWithCaptionMessage().GetMessage(); inner != nil {
		if m, k, mt, c := unwrapViewOnceRec(inner, explicitVO, depth+1); m != nil {
			return m, k, mt, c
		}
	}

	if img := msg.GetImageMessage(); img != nil && (explicitVO || img.GetViewOnce()) {
		return img, "photo", img.GetMimetype(), img.GetCaption()
	}
	if vid := msg.GetVideoMessage(); vid != nil && (explicitVO || vid.GetViewOnce()) {
		return vid, "video", vid.GetMimetype(), vid.GetCaption()
	}
	if aud := msg.GetAudioMessage(); aud != nil && (explicitVO || aud.GetViewOnce()) {
		return aud, "audio", aud.GetMimetype(), ""
	}
	if doc := msg.GetDocumentMessage(); doc != nil && explicitVO {
		return doc, "document", doc.GetMimetype(), doc.GetCaption()
	}
	return nil, "", "", ""
}

func extractViewOnceFromEvent(ev *events.Message) (whatsmeow.DownloadableMessage, string, string, string) {
	if ev == nil {
		return nil, "", "", ""
	}
	isVO := ev.IsViewOnce || ev.IsViewOnceV2 || ev.IsViewOnceV2Extension
	if m, k, mt, c := unwrapViewOnceRec(ev.Message, isVO, 0); m != nil {
		return m, k, mt, c
	}
	if ev.RawMessage != nil {
		if m, k, mt, c := unwrapViewOnceRec(ev.RawMessage, isVO, 0); m != nil {
			return m, k, mt, c
		}
	}
	return nil, "", "", ""
}

func extFromMime(mimeType, kind string) string {
	switch strings.ToLower(strings.Split(mimeType, ";")[0]) {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "video/mp4":
		return ".mp4"
	case "audio/ogg":
		return ".ogg"
	case "audio/mpeg":
		return ".mp3"
	}
	if exts, err := mime.ExtensionsByType(mimeType); err == nil && len(exts) > 0 {
		return exts[0]
	}
	switch kind {
	case "photo":
		return ".jpg"
	case "video":
		return ".mp4"
	case "audio":
		return ".ogg"
	default:
		return ".bin"
	}
}

func resolveSender(ctx context.Context, client *whatsmeow.Client, info types.MessageInfo) string {
	senderJID := info.Sender.ToNonAD()
	phoneJID := senderJID
	if senderJID.Server == types.HiddenUserServer {
		if !info.SenderAlt.IsEmpty() {
			phoneJID = info.SenderAlt.ToNonAD()
		} else if client.Store != nil && client.Store.LIDs != nil {
			if pn, err := client.Store.LIDs.GetPNForLID(ctx, senderJID); err == nil && !pn.IsEmpty() {
				phoneJID = pn.ToNonAD()
			}
		}
	}

	contactName := ""
	pushName := strings.TrimSpace(info.PushName)

	if client.Store != nil && client.Store.Contacts != nil {
		for _, jid := range []types.JID{phoneJID, senderJID} {
			if jid.IsEmpty() {
				continue
			}
			if c, err := client.Store.Contacts.GetContact(ctx, jid); err == nil && c.Found {
				if contactName == "" {
					if c.FullName != "" {
						contactName = c.FullName
					} else if c.FirstName != "" {
						contactName = c.FirstName
					}
				}
				if pushName == "" && c.PushName != "" {
					pushName = c.PushName
				}
			}
		}
	}

	phone := ""
	if phoneJID.Server != types.HiddenUserServer && phoneJID.User != "" {
		phone = "+" + strings.TrimPrefix(phoneJID.User, "+")
	}

	groupName := ""
	if info.IsGroup {
		gctx, gcancel := context.WithTimeout(ctx, 4*time.Second)
		grp, err := client.GetGroupInfo(gctx, info.Chat)
		gcancel()
		if err == nil && grp != nil {
			groupName = grp.Name
		}
	}

	return formatSenderLabel(contactName, pushName, phone, groupName)
}

func downloadWithRetry(ctx context.Context, client *whatsmeow.Client, media whatsmeow.DownloadableMessage) ([]byte, error) {
	delays := []time.Duration{0, 2 * time.Second, 5 * time.Second, 10 * time.Second}
	var lastErr error
	for i, d := range delays {
		if d > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(d):
			}
		}
		dlCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		data, err := client.Download(dlCtx, media)
		cancel()
		if err == nil && len(data) > 0 {
			return data, nil
		}
		lastErr = err
		logLine("Tentative téléchargement %d/%d échouée (%v), nouvel essai...", i+1, len(delays), err)
	}
	return nil, lastErr
}

func writeAtomic(dst string, data []byte) error {
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// writeSafeCompare compare octet par octet si le nom de fichier existe déjà :
// - mêmes octets (même image) : garde le fichier existant intact ;
// - octets différents : ajoute _2, _3, ... pour ne rien écraser.
func writeSafeCompare(dst string, data []byte) (string, bool, error) {
	ext := filepath.Ext(dst)
	base := strings.TrimSuffix(dst, ext)
	candidate := dst
	for i := 1; i <= 999; i++ {
		if i > 1 {
			candidate = fmt.Sprintf("%s_%d%s", base, i, ext)
		}
		existing, err := os.ReadFile(candidate)
		if err != nil {
			if os.IsNotExist(err) {
				if werr := writeAtomic(candidate, data); werr != nil {
					return "", false, werr
				}
				return candidate, false, nil
			}
			return "", false, err
		}
		if bytes.Equal(existing, data) {
			return candidate, true, nil
		}
	}
	return "", false, fmt.Errorf("trop de collisions de nom pour %s", dst)
}

func linkOrCopySafe(srcPath, dstPath string, data []byte) (string, error) {
	if existing, err := os.ReadFile(dstPath); err == nil {
		if bytes.Equal(existing, data) {
			return dstPath, nil
		}
		finalPath, _, werr := writeSafeCompare(dstPath, data)
		return finalPath, werr
	}
	if err := os.Link(srcPath, dstPath); err == nil {
		return dstPath, nil
	}
	finalPath, _, werr := writeSafeCompare(dstPath, data)
	return finalPath, werr
}

func notifyDesktop(title, body string) {
	if gNoNotify {
		return
	}
	if gNotifyHelper != "" {
		if _, err := os.Stat(gNotifyHelper); err == nil {
			cmd := exec.Command(gNotifyHelper, title, body)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			_ = cmd.Start()
			return
		}
	}
	if ns, err := exec.LookPath("notify-send"); err == nil {
		cmd := exec.Command(ns, "-a", "WhatsApp ViewOnce", "-i", "image-x-generic", title, body)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		_ = cmd.Start()
	}
}

func handleViewOnce(client *whatsmeow.Client, ev *events.Message) {
	if ev.Info.IsFromMe {
		return
	}
	media, kind, mimeType, caption := extractViewOnceFromEvent(ev)
	if media == nil {
		if ev.IsViewOnce || ev.IsViewOnceV2 || ev.IsViewOnceV2Extension {
			logLine("AVERTISSEMENT : événement ViewOnce reçu (id=%s) mais média non reconnu.", ev.Info.ID)
		}
		return
	}

	msgID := ev.Info.ID
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	t0 := time.Now()
	senderCh := make(chan string, 1)
	go func() {
		senderCh <- resolveSender(ctx, client, ev.Info)
	}()

	tDl := time.Now()
	data, err := downloadWithRetry(ctx, client, media)
	dlMs := time.Since(tDl).Milliseconds()
	sender := <-senderCh
	if err != nil {
		logLine("Erreur définitive téléchargement (%s): %v", sender, err)
		logTiming("ERR sender=%q kind=%s key=%s dl=%dms err=%q", sender, kind, msgID, dlMs, err.Error())
		return
	}

	tHash := time.Now()
	sum := sha256.Sum256(data)
	hashHex := hex.EncodeToString(sum[:])
	hashMs := time.Since(tHash).Milliseconds()
	if !markSeen(hashHex) {
		logLine("Déjà sauvegardé (%s), ignoré.", hashHex[:12])
		return
	}

	now := ev.Info.Timestamp
	if now.IsZero() {
		now = time.Now()
	}
	now = now.Local()

	dayFolder := fmt.Sprintf("%s - %s", now.Format("2006-01-02_15h04"), sender)
	ext := extFromMime(mimeType, kind)
	fileName := fmt.Sprintf("%s_%s_%s%s", now.Format("2006-01-02_15h04m05s"), kind, hashHex[:8], ext)
	allName := fmt.Sprintf("%s_%s_%s%s", now.Format("2006-01-02_15h04"), sender, hashHex[:8], ext)
	sizeB := len(data)

	tWrite := time.Now()
	sessionDir := filepath.Join(gOutDir, dayFolder)
	if err := os.MkdirAll(sessionDir, 0755); err != nil {
		logLine("Erreur mkdir %s: %v", sessionDir, err)
		return
	}
	_ = os.MkdirAll(gAllDir, 0755)
	dstSession, _, err := writeSafeCompare(filepath.Join(sessionDir, fileName), data)
	if err != nil {
		logLine("Erreur écriture %s: %v", filepath.Join(sessionDir, fileName), err)
		return
	}
	if caption != "" {
		capPath := strings.TrimSuffix(dstSession, ext) + ".txt"
		_, _, _ = writeSafeCompare(capPath, []byte(caption+"\n"))
	}
	dstAll := filepath.Join(gAllDir, allName)
	_, _ = linkOrCopySafe(dstSession, dstAll, data)
	writeMs := time.Since(tWrite).Milliseconds()
	totalMs := time.Since(t0).Milliseconds()

	logLine("Sauvegardé SANS VU en %dms (dl=%dms hash=%dms write=%dms, %d Ko) -> %s",
		totalMs, dlMs, hashMs, writeMs, sizeB/1024, dstSession)
	logTiming("OK sender=%q kind=%s size=%dB key=%s | dl=%dms hash=%dms write=%dms TOTAL=%dms",
		sender, kind, sizeB, msgID, dlMs, hashMs, writeMs, totalMs)
	notifyDesktop("Vue unique sauvegardée", fmt.Sprintf("%s (%s, %d ms) — %s", sender, kind, totalMs, dayFolder))

	gSavedCnt.Add(1)
	data = nil
	debug.FreeOSMemory()
}

func reconnectOnResume(ctx context.Context, client *whatsmeow.Client) {
	if !reconnMu.TryLock() {
		return
	}
	defer reconnMu.Unlock()

	logLine("Réveil de veille détecté -> reconnexion rapide WhatsApp...")
	client.Disconnect()

	delays := []time.Duration{2 * time.Second, 3 * time.Second, 5 * time.Second, 8 * time.Second, 12 * time.Second}
	for _, d := range delays {
		select {
		case <-ctx.Done():
			return
		case <-time.After(d):
		}
		if err := client.Connect(); err == nil {
			logLine("Reconnecté après veille (rattrapage des vues uniques en attente).")
			return
		}
	}
	logLine("Reconnexion après veille reportée (réseau indisponible, auto-reconnexion active).")
}

func checkAndHealDBIfNeeded(ctx context.Context, dbPath string) bool {
	if _, err := os.Stat(dbPath); err != nil {
		return false
	}
	rawDB, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(3000)")
	if err != nil {
		return false
	}
	var chk string
	err = rawDB.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&chk)
	_ = rawDB.Close()
	if err == nil && chk == "ok" {
		return false
	}
	logLine("Base SQLite endommagée (%q, err=%v) -> réparation automatique...", chk, err)

	oldDSN := "file:" + dbPath + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(3000)"
	oldCont, err := sqlstore.New(ctx, "sqlite", oldDSN, fileWarnLogger{mod: "HEAL"})
	if err != nil {
		return false
	}
	oldDev, err := oldCont.GetFirstDevice(ctx)
	if err != nil || oldDev == nil || oldDev.ID == nil {
		_ = oldCont.Close()
		return false
	}
	var contacts map[types.JID]types.ContactInfo
	if oldDev.Contacts != nil {
		contacts, _ = oldDev.Contacts.GetAllContacts(ctx)
	}
	_ = oldCont.Close()

	_ = os.Rename(dbPath, dbPath+".corrupt.bak")
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	newDSN := "file:" + dbPath + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	newCont, err := sqlstore.New(ctx, "sqlite", newDSN, fileWarnLogger{mod: "HEAL"})
	if err != nil {
		return false
	}
	newDev := newCont.NewDevice()
	newDev.ID = oldDev.ID
	newDev.LID = oldDev.LID
	newDev.RegistrationID = oldDev.RegistrationID
	newDev.NoiseKey = oldDev.NoiseKey
	newDev.IdentityKey = oldDev.IdentityKey
	newDev.SignedPreKey = oldDev.SignedPreKey
	newDev.AdvSecretKey = oldDev.AdvSecretKey
	newDev.Account = oldDev.Account
	newDev.Platform = oldDev.Platform
	newDev.BusinessName = oldDev.BusinessName
	newDev.PushName = oldDev.PushName
	newDev.FacebookUUID = oldDev.FacebookUUID
	newDev.LIDMigrationTimestamp = oldDev.LIDMigrationTimestamp
	newDev.Initialized = true
	if err := newDev.Save(ctx); err != nil {
		_ = newCont.Close()
		return false
	}
	if len(contacts) > 0 && newDev.Contacts != nil {
		entries := make([]store.ContactEntry, 0, len(contacts))
		for jid, ci := range contacts {
			entries = append(entries, store.ContactEntry{JID: jid, FirstName: ci.FirstName, FullName: ci.FullName})
		}
		_ = newDev.Contacts.PutAllContactNames(ctx, entries)
	}
	_ = newCont.Close()
	_ = os.Chmod(dbPath, 0600)
	logLine("Base SQLite réparée (%s, %d contacts conservés).", oldDev.ID.String(), len(contacts))
	return true
}

func main() {
	defOut, defState, defNotify := defaultPaths()

	showVersion := flag.Bool("version", false, "Afficher la version et quitter")
	linkMode := flag.Bool("link", false, "Afficher le QR code pour associer le compte WhatsApp")
	pairPhone := flag.String("pair-phone", "", "Associer par code 8 caractères (format international sans +, ex: 33612345678)")
	outDirFlag := flag.String("out-dir", defOut, "Dossier racine des sauvegardes")
	stateDirFlag := flag.String("state-dir", defState, "Dossier SQLite de session et logs")
	notifyFlag := flag.String("notify-helper", defNotify, "Script de notification bureau personnalisé (fallback: notify-send)")
	noNotifyFlag := flag.Bool("no-notify", false, "Désactiver les notifications bureau")
	flag.Parse()

	if *showVersion {
		fmt.Printf("wa-viewonce %s\n", appVersion)
		return
	}

	gOutDir = *outDirFlag
	gAllDir = filepath.Join(gOutDir, "tout")
	gSeenIdx = filepath.Join(gOutDir, ".wa_seen.idx")
	gStateDir = *stateDirFlag
	gDBPath = filepath.Join(gStateDir, "session.db")
	gLogFile = filepath.Join(gStateDir, "wa-viewonce.log")
	gTimingLog = filepath.Join(gStateDir, "wa-viewonce-timing.log")
	gNotifyHelper = *notifyFlag
	gNoNotify = *noNotifyFlag

	if err := os.MkdirAll(gStateDir, 0700); err != nil {
		fmt.Fprintf(os.Stderr, "Erreur création dossier état: %v\n", err)
		os.Exit(1)
	}
	_ = os.MkdirAll(gAllDir, 0755)
	loadSeen()
	loadDNSCache(filepath.Join(gStateDir, "dns-cache.json"))

	// Profil compagnon Android hybride :
	// - DeviceProps.Os = "Chrome", PlatformType = ANDROID_PHONE (16), Version = 10.15.7
	// - BaseClientPayload.UserAgent.Platform = ANDROID (0), Device = "Android"
	// - BaseClientPayload.UserAgent.OsVersion & OsBuildNumber = "0.1" (évite 516 / 401 cco)
	// - BaseClientPayload.WebInfo = nil
	// Permet à WhatsApp de livrer les clés de déchiffrement des vues uniques au lieu d'un stub unavailable.
	osLabel := "Chrome"
	store.DeviceProps.Os = &osLabel
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_ANDROID_PHONE.Enum()
	store.DeviceProps.Version = &waCompanionReg.DeviceProps_AppVersion{
		Primary:   proto.Uint32(10),
		Secondary: proto.Uint32(15),
		Tertiary:  proto.Uint32(7),
	}
	store.BaseClientPayload.UserAgent.Platform = waWa6.ClientPayload_UserAgent_ANDROID.Enum()
	store.BaseClientPayload.UserAgent.Device = proto.String("Android")
	store.BaseClientPayload.UserAgent.OsVersion = proto.String("0.1")
	store.BaseClientPayload.UserAgent.OsBuildNumber = proto.String("0.1")
	store.BaseClientPayload.WebInfo = nil

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	healedDB := checkAndHealDBIfNeeded(ctx, gDBPath)

	dsn := "file:" + gDBPath + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-4000)&_pragma=mmap_size(16777216)"
	container, err := sqlstore.New(ctx, "sqlite", dsn, fileWarnLogger{mod: "DB"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Erreur SQLite: %v\n", err)
		os.Exit(1)
	}
	_ = os.Chmod(gDBPath, 0600)

	deviceStore, err := container.GetFirstDevice(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Erreur device store: %v\n", err)
		os.Exit(1)
	}

	client := whatsmeow.NewClient(deviceStore, fileWarnLogger{mod: "WA"})
	client.DangerousInternals().SetTransport(makeFastTransport(), whatsmeow.SetProxyOptions{})
	client.QRClientType = whatsmeow.PairClientChrome
	client.EnableAutoReconnect = true
	client.AutoTrustIdentity = true

	if *pairPhone != "" {
		if client.Store.ID != nil {
			fmt.Println("Déjà associé (" + client.Store.ID.User + "). Supprime d'abord " + gDBPath + " pour réassocier.")
			return
		}
		qrReady := make(chan struct{}, 1)
		pairedCh := make(chan struct{}, 1)
		client.AddEventHandler(func(raw any) {
			switch raw.(type) {
			case *events.QR:
				select {
				case qrReady <- struct{}{}:
				default:
				}
			case *events.Connected:
				select {
				case pairedCh <- struct{}{}:
				default:
				}
			}
		})
		if err := client.Connect(); err != nil {
			fmt.Fprintf(os.Stderr, "Erreur connexion: %v\n", err)
			os.Exit(1)
		}
		select {
		case <-qrReady:
		case <-time.After(8 * time.Second):
		}
		code, err := client.PairPhone(ctx, *pairPhone, true, whatsmeow.PairClientChrome, "Chrome (Android)")
		if err != nil {
			fmt.Fprintf(os.Stderr, "Erreur code d'association: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("\nCODE WHATSAPP : %s\n", code)
		fmt.Println("Entre ce code sur ton téléphone : WhatsApp -> Appareils connectés -> Connecter un appareil -> Associer avec un numéro de téléphone")
		_ = os.Stdout.Sync()
		paired := false
		select {
		case <-pairedCh:
			paired = true
			fmt.Println("\nAssociation réussie ! Synchronisation initiale (4 s)...")
			time.Sleep(4 * time.Second)
		case <-time.After(120 * time.Second):
			fmt.Fprintln(os.Stderr, "Délai expiré.")
		case <-ctx.Done():
		}
		client.Disconnect()
		if !paired || client.Store.ID == nil {
			os.Exit(1)
		}
		fmt.Println("Confirmé : appareil associé.")
		return
	}

	if *linkMode {
		if client.Store.ID != nil {
			fmt.Println("Déjà associé (" + client.Store.ID.User + "). Supprime d'abord " + gDBPath + " pour réassocier.")
			return
		}
		qrChan, err := client.GetQRChannel(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Erreur QR channel: %v\n", err)
			os.Exit(1)
		}
		if err := client.Connect(); err != nil {
			fmt.Fprintf(os.Stderr, "Erreur connexion WhatsApp: %v\n", err)
			os.Exit(1)
		}
		paired := false
		for evt := range qrChan {
			switch evt.Event {
			case "code":
				fmt.Print("\033[H\033[2J")
				fmt.Println("Scanne ce QR code dans WhatsApp (Menu -> Appareils connectés -> Connecter un appareil) :")
				qrterminal.GenerateHalfBlock(evt.Code, qrterminal.L, os.Stdout)
			case "success":
				paired = true
				fmt.Println("\nAssociation réussie ! Synchronisation initiale (4 s)...")
				time.Sleep(4 * time.Second)
				client.Disconnect()
			default:
				fmt.Println("Événement QR:", evt.Event)
			}
		}
		if !paired || client.Store.ID == nil {
			client.Disconnect()
			fmt.Fprintln(os.Stderr, "Échec ou délai expiré : WhatsApp n'est PAS associé.")
			os.Exit(1)
		}
		fmt.Println("Confirmé : appareil associé.")
		return
	}

	if client.Store.ID == nil {
		logLine("WhatsApp non associé. Lance 'wa-viewonce-link' (ou 'wa-viewonce --link' / '--pair-phone') une seule fois.")
		<-ctx.Done()
		return
	}

	usrCh := make(chan os.Signal, 2)
	signal.Notify(usrCh, syscall.SIGUSR1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-usrCh:
				go reconnectOnResume(ctx, client)
			}
		}
	}()

	var prekeysHealed atomic.Bool
	tConnectStart := time.Now()

	client.AddEventHandler(func(raw any) {
		switch ev := raw.(type) {
		case *events.Message:
			go handleViewOnce(client, ev)
		case *events.UndecryptableMessage:
			if ev.IsUnavailable && ev.UnavailableType == events.UnavailableTypeViewOnce && !ev.Info.IsFromMe {
				logLine("ATTENTION : vue unique reçue comme 'unavailable' (id=%s) -> réassocie la session (wa-viewonce-link --reset).", ev.Info.ID)
				logTiming("UNAVAILABLE key=%s reason=view_once_unavailable", ev.Info.ID)
			}
		case *events.Connected:
			_ = client.SendPresence(ctx, types.PresenceUnavailable)
			logLine("Connecté à WhatsApp Multi-Appareil en %dms (dossier=%s).", time.Since(tConnectStart).Milliseconds(), gOutDir)
			if healedDB && prekeysHealed.CompareAndSwap(false, true) {
				go func() {
					pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
					defer pcancel()
					client.DangerousInternals().UploadPreKeys(pctx, true)
					logLine("Nouvelles pré-clés Signal envoyées après réparation DB.")
				}()
			}
		case *events.OfflineSyncCompleted:
			logLine("Synchro hors-ligne terminée (%d événements rattrapés).", ev.Count)
			debug.FreeOSMemory()
		case *events.HistorySync:
			debug.FreeOSMemory()
		case *events.LoggedOut:
			logLine("Session déconnectée depuis le téléphone. Relance 'wa-viewonce-link --reset'.")
		}
	})

	for attempt := 0; attempt < 10 && ctx.Err() == nil; attempt++ {
		tConnectStart = time.Now()
		if err := client.Connect(); err == nil {
			break
		} else {
			logLine("Connexion initiale en attente (%v), nouvel essai dans 5s...", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}

	<-ctx.Done()
	client.Disconnect()
}
