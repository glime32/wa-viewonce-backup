package main

import (
	"os"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestFormatSenderLabel(t *testing.T) {
	got := formatSenderLabel("Alice Martin", "Alice", "33600000001", "")
	want := "Alice-Martin (Alice) +33600000001"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	got2 := formatSenderLabel("", "Jean Dupont", "+33600000002", "")
	want2 := "Jean-Dupont +33600000002"
	if got2 != want2 {
		t.Fatalf("got %q, want %q", got2, want2)
	}
	got3 := formatSenderLabel("Alice Martin", "Alice", "+33600000001", "Projet Fedora")
	want3 := "Projet-Fedora - Alice-Martin (Alice) +33600000001"
	if got3 != want3 {
		t.Fatalf("got %q, want %q", got3, want3)
	}
}

func TestWriteSafeCompare(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "photo.jpg")
	imgA := []byte("IMAGE_A_BYTES")
	imgB := []byte("IMAGE_B_DIFFERENT")

	p1, same1, err := writeSafeCompare(dst, imgA)
	if err != nil || same1 || p1 != dst {
		t.Fatalf("first write failed: p=%q same=%v err=%v", p1, same1, err)
	}
	p2, same2, err := writeSafeCompare(dst, imgA)
	if err != nil || !same2 || p2 != dst {
		t.Fatalf("same-image write failed: p=%q same=%v err=%v", p2, same2, err)
	}
	p3, same3, err := writeSafeCompare(dst, imgB)
	want3 := filepath.Join(dir, "photo_2.jpg")
	if err != nil || same3 || p3 != want3 {
		t.Fatalf("diff-image write failed: p=%q same=%v err=%v", p3, same3, err)
	}
	if b, _ := os.ReadFile(dst); string(b) != string(imgA) {
		t.Fatalf("original image was overwritten")
	}
	if b, _ := os.ReadFile(want3); string(b) != string(imgB) {
		t.Fatalf("second image content mismatch")
	}
}

func TestExtractViewOnceUnwrappedByWhatsmeow(t *testing.T) {
	ev := &events.Message{
		IsViewOnce:   true,
		IsViewOnceV2: true,
		Message: &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{
				Mimetype: proto.String("image/jpeg"),
				Caption:  proto.String("hello"),
			},
		},
	}
	media, kind, mt, cap := extractViewOnceFromEvent(ev)
	if media == nil || kind != "photo" || mt != "image/jpeg" || cap != "hello" {
		t.Fatalf("expected photo/image/jpeg/hello, got media=%v kind=%q mt=%q cap=%q", media, kind, mt, cap)
	}
}

func TestExtractViewOnceRawFallback(t *testing.T) {
	ev := &events.Message{
		RawMessage: &waE2E.Message{
			ViewOnceMessageV2: &waE2E.FutureProofMessage{
				Message: &waE2E.Message{
					VideoMessage: &waE2E.VideoMessage{
						Mimetype: proto.String("video/mp4"),
					},
				},
			},
		},
	}
	media, kind, mt, _ := extractViewOnceFromEvent(ev)
	if media == nil || kind != "video" || mt != "video/mp4" {
		t.Fatalf("expected video/video/mp4, got media=%v kind=%q mt=%q", media, kind, mt)
	}
}

func TestNormalPhotoIgnored(t *testing.T) {
	ev := &events.Message{
		Message: &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{
				Mimetype: proto.String("image/jpeg"),
			},
		},
	}
	media, _, _, _ := extractViewOnceFromEvent(ev)
	if media != nil {
		t.Fatalf("normal photo should not trigger ViewOnce")
	}
}
