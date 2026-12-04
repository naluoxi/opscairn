package auth

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"sync"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

func appearanceServicePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 3), G: uint8(y * 4), B: 90, A: 255})
		}
	}
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func appearanceKeep(version idgen.Long) AppearanceUpdate {
	return AppearanceUpdate{Version: version, AppearanceOpacities: defaultAppearance().AppearanceOpacities,
		Media: map[string]string{"avatar": "keep", "page": "keep", "workspace": "keep", "terminal": "keep"}}
}

func TestAppearancePersistenceOwnershipAndFontCompatibility(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	other, _, err := f.svc.CreateUserWithRole(ctx, "appearance-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	initial, err := f.svc.Appearance(ctx, f.user)
	if err != nil || initial.Version != 0 || initial.PageMaskOpacity != 80 || initial.TerminalTextOpacity != 100 ||
		len(initial.Media) != 7 || initial.Mobile != initial.AppearanceOpacities {
		t.Fatalf("unexpected defaults: %+v: %v", initial, err)
	}
	if _, err := f.svc.PutPreferences(ctx, f.user, Preferences{TerminalFontFamily: "fira-code", TerminalFontSize: 17}); err != nil {
		t.Fatal(err)
	}
	input := appearanceKeep(0)
	input.PrimaryColor = "#ABCDEF"
	input.PageMaskOpacity, input.TerminalTextOpacity = 35, 60
	input.Media["avatar"], input.Media["page"] = "replace", "replace"
	picture := appearanceServicePNG(t)
	saved, err := f.svc.PutAppearance(ctx, f.user, f.session, input, map[string][]byte{"avatar": picture, "page": picture})
	if err != nil || saved.Version != 1 || saved.PrimaryColor != "#abcdef" || saved.PageMaskOpacity != 35 || saved.TerminalTextOpacity != 60 || saved.Media["avatar"] == nil || saved.Media["page"] == nil {
		t.Fatalf("save: %+v: %v", saved, err)
	}
	avatar, page := saved.Media["avatar"], saved.Media["page"]
	for slot, media := range map[string]*AppearanceMedia{"avatar": avatar, "page": page} {
		metadata, raw, err := f.svc.AppearanceMedia(ctx, f.user, media.ID)
		if err != nil || metadata.ID != media.ID || len(raw) != media.SizeBytes || metadata.Width != 64 || metadata.Height != 48 {
			t.Fatalf("read %s: %+v: %v", slot, metadata, err)
		}
		if _, _, err := f.svc.AppearanceMedia(ctx, other, media.ID); !errors.Is(err, ErrAppearanceNotFound) {
			t.Fatal("administrator read another user's private image", err)
		}
	}
	if avatar.MediaType != "image/png" || page.MediaType != "image/jpeg" {
		t.Fatalf("unexpected canonical media types: %s %s", avatar.MediaType, page.MediaType)
	}
	reloaded := NewService(f.db, time.Hour, 4, f.svc.ids)
	value, err := reloaded.Appearance(ctx, f.user)
	if err != nil || value.Media["page"].ID != page.ID || value.TerminalTextOpacity != 60 {
		t.Fatalf("appearance did not survive service reload: %+v: %v", value, err)
	}
	input = appearanceKeep(1)
	input.Media["page"] = "replace"
	replaced, err := reloaded.PutAppearance(ctx, f.user, f.session, input, map[string][]byte{"page": picture})
	if err != nil || replaced.Media["page"].ID == page.ID || replaced.Media["avatar"].ID != avatar.ID {
		t.Fatalf("replacement lost another slot or reused ID: %+v: %v", replaced, err)
	}
	if _, _, err := reloaded.AppearanceMedia(ctx, f.user, page.ID); !errors.Is(err, ErrAppearanceNotFound) {
		t.Fatal("replaced media URL remained readable", err)
	}
	input = appearanceKeep(2)
	input.Media["avatar"] = "remove"
	removed, err := reloaded.PutAppearance(ctx, f.user, f.session, input, nil)
	if err != nil || removed.Version != 3 || removed.Media["avatar"] != nil || removed.Media["page"] == nil {
		t.Fatalf("remove: %+v: %v", removed, err)
	}
	if _, _, err := reloaded.AppearanceMedia(ctx, f.user, avatar.ID); !errors.Is(err, ErrAppearanceNotFound) {
		t.Fatal("removed avatar remained readable", err)
	}
	font, err := reloaded.Preferences(ctx, f.user)
	if err != nil || font.TerminalFontFamily != "fira-code" || font.TerminalFontSize != 17 || font.Version != 1 {
		t.Fatalf("appearance changed existing font preferences: %+v: %v", font, err)
	}
	if _, err := reloaded.PutPreferences(ctx, f.user, Preferences{TerminalFontFamily: "hack", TerminalFontSize: 13, Version: 1}); err != nil {
		t.Fatal(err)
	}
	value, err = reloaded.Appearance(ctx, f.user)
	if err != nil || value.Version != 3 || value.Media["page"].ID != removed.Media["page"].ID {
		t.Fatalf("font save changed appearance: %+v: %v", value, err)
	}
	otherValue, err := reloaded.Appearance(ctx, other)
	if err != nil || otherValue.Version != 0 || otherValue.Media["page"] != nil {
		t.Fatal("appearance leaked between users", err)
	}
	if _, err := reloaded.PutAppearance(ctx, f.user, f.session, appearanceKeep(2), nil); !errors.Is(err, ErrPreferencesConflict) {
		t.Fatal("stale appearance overwrite accepted", err)
	}
	if _, err := f.db.Exec("UPDATE users SET enabled=false WHERE id=$1", f.user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Appearance(ctx, f.user); !errors.Is(err, ErrPreferencesDenied) {
		t.Fatal("disabled user read appearance", err)
	}
	if _, err := reloaded.PutAppearance(ctx, f.user, f.session, appearanceKeep(3), nil); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("disabled user saved appearance", err)
	}
}

func TestDeviceWallpapersShareVersionButPreserveOtherSlots(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := t.Context()
	input := appearanceKeep(0)
	mobile := input.AppearanceOpacities
	mobile.PageMaskOpacity, mobile.PageTextOpacity = 16, 0
	input.Mobile = &mobile
	for _, slot := range mobileAppearanceSlots {
		input.Media[slot] = "keep"
	}
	input.Media["page"], input.Media["mobile_page"] = "replace", "replace"
	picture := appearanceServicePNG(t)
	first, err := f.svc.PutAppearance(ctx, f.user, f.session, input, map[string][]byte{"page": picture, "mobile_page": picture})
	if err != nil || first.Mobile != mobile || first.PageMaskOpacity != 80 ||
		first.Media["mobile_page"] == nil || first.Media["page"] == nil || first.Media["mobile_page"].ID == first.Media["page"].ID {
		t.Fatalf("first device save: %+v: %v", first, err)
	}
	other, _, err := f.svc.CreateUserWithRole(ctx, "wallpaper-other", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.AppearanceMedia(ctx, other, first.Media["mobile_page"].ID); !errors.Is(err, ErrAppearanceNotFound) {
		t.Fatal("another account could read mobile wallpaper", err)
	}
	legacy := appearanceKeep(first.Version)
	legacy.PageMaskOpacity = 29
	legacy.Media["page"] = "replace"
	desktop, err := f.svc.PutAppearance(ctx, f.user, f.session, legacy, map[string][]byte{"page": picture})
	if err != nil || desktop.Mobile != mobile || desktop.Media["mobile_page"] == nil ||
		desktop.Media["mobile_page"].ID != first.Media["mobile_page"].ID || desktop.PageMaskOpacity != 29 {
		t.Fatalf("legacy save changed mobile: %+v: %v", desktop, err)
	}
	input.Media["page"], input.Media["mobile_page"] = "keep", "remove"
	if _, err := f.svc.PutAppearance(ctx, f.user, f.session, input, nil); !errors.Is(err, ErrPreferencesConflict) {
		t.Fatal("stale mobile save overwrote desktop", err)
	}
	input.Version = desktop.Version
	input.AppearanceOpacities = desktop.AppearanceOpacities
	mobile.PageTextOpacity = 76
	if _, err := f.svc.PutAppearance(ctx, f.user, f.session, input, nil); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewService(f.db, time.Hour, 4, f.svc.ids).Appearance(ctx, f.user)
	if err != nil || reloaded.Media["mobile_page"] != nil || reloaded.Media["page"] == nil ||
		reloaded.Media["page"].ID != desktop.Media["page"].ID || reloaded.Mobile != mobile ||
		reloaded.AppearanceOpacities != desktop.AppearanceOpacities {
		t.Fatalf("read after mobile removal: %+v: %v", reloaded, err)
	}
	if _, _, err := f.svc.AppearanceMedia(ctx, f.user, first.Media["mobile_page"].ID); !errors.Is(err, ErrAppearanceNotFound) {
		t.Fatal("removed mobile image remains readable", err)
	}
}

func TestAppearanceConcurrentSaveAndAuditRollback(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	picture := appearanceServicePNG(t)
	for version := 0; version < 2; version++ {
		var group sync.WaitGroup
		results := make(chan error, 2)
		for _, opacity := range []int{30, 70} {
			group.Add(1)
			go func() {
				defer group.Done()
				input := appearanceKeep(idgen.Long(version))
				input.PageMaskOpacity = opacity
				input.Media["avatar"] = "replace"
				_, err := f.svc.PutAppearance(ctx, f.user, f.session, input, map[string][]byte{"avatar": picture})
				results <- err
			}()
		}
		group.Wait()
		close(results)
		var success, conflict int
		for err := range results {
			if err == nil {
				success++
			} else if errors.Is(err, ErrPreferencesConflict) {
				conflict++
			} else {
				t.Fatal(err)
			}
		}
		if success != 1 || conflict != 1 {
			t.Fatalf("concurrent saves success=%d conflict=%d", success, conflict)
		}
	}
	before, err := f.svc.Appearance(ctx, f.user)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`CREATE FUNCTION reject_appearance_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.action='user.appearance.update' THEN RAISE EXCEPTION 'test failure'; END IF; RETURN NEW; END;
$$; CREATE TRIGGER reject_appearance_audit BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION reject_appearance_audit()`); err != nil {
		t.Fatal(err)
	}
	input := appearanceKeep(2)
	input.Media["avatar"], input.Media["page"] = "remove", "replace"
	if _, err := f.svc.PutAppearance(ctx, f.user, f.session, input, map[string][]byte{"page": picture}); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatal("audit failure did not abort save", err)
	}
	after, err := f.svc.Appearance(ctx, f.user)
	if err != nil || after.Version != before.Version || after.Media["avatar"].ID != before.Media["avatar"].ID || after.Media["page"] != nil {
		t.Fatalf("failed transaction lost original media or left new media: %+v: %v", after, err)
	}
	var mediaCount, auditCount int
	if err := f.db.QueryRow("SELECT count(*) FROM user_appearance_media").Scan(&mediaCount); err != nil || mediaCount != 1 {
		t.Fatalf("orphan media count=%d: %v", mediaCount, err)
	}
	if err := f.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action='user.appearance.update'").Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("save/audit atomicity count=%d: %v", auditCount, err)
	}
}

func TestAppearanceValidationAndDecodeQueueCancellation(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	for _, color := range []string{"red", "#abc", "#abcdef00", "#aabbcz", " #aabbcc", "var(--oc-primary)"} {
		input := appearanceKeep(0)
		input.PrimaryColor = color
		if _, err := f.svc.PutAppearance(ctx, f.user, f.session, input, nil); !errors.Is(err, ErrAppearanceInvalid) {
			t.Fatalf("invalid primary color %q accepted: %v", color, err)
		}
	}
	for _, field := range []int{-1, 101} {
		input := appearanceKeep(0)
		input.PageTextOpacity = field
		if _, err := f.svc.PutAppearance(ctx, f.user, f.session, input, nil); !errors.Is(err, ErrAppearanceInvalid) {
			t.Fatal("invalid opacity accepted", err)
		}
	}
	input := appearanceKeep(0)
	input.Media["page"] = "replace"
	if _, err := f.svc.PutAppearance(ctx, f.user, f.session, input, nil); !errors.Is(err, ErrAppearanceInvalid) {
		t.Fatal("replacement without file accepted", err)
	}
	if _, err := f.svc.PutAppearance(ctx, f.user, f.session, appearanceKeep(0), map[string][]byte{"foreign": {1}}); !errors.Is(err, ErrAppearanceInvalid) {
		t.Fatal("unknown media slot accepted", err)
	}
	appearanceDecodeSlots <- struct{}{}
	appearanceDecodeSlots <- struct{}{}
	defer func() { <-appearanceDecodeSlots; <-appearanceDecodeSlots }()
	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := f.svc.PutAppearance(wait, f.user, f.session, input, map[string][]byte{"page": appearanceServicePNG(t)}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("saturated decoder did not honor cancellation", err)
	}
	value, err := f.svc.Appearance(ctx, f.user)
	if err != nil || value.Version != 0 {
		t.Fatal("canceled normalization wrote data", err)
	}
}

func TestAppearanceSessionRevokedWhileWaitingToSave(t *testing.T) {
	f := newSecurityFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	blocker, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", f.user.ID); err != nil {
		t.Fatal(err)
	}
	input := appearanceKeep(0)
	input.Media["avatar"] = "replace"
	picture := appearanceServicePNG(t)
	result := make(chan error, 1)
	go func() {
		_, err := f.svc.PutAppearance(ctx, f.user, f.session, input, map[string][]byte{"avatar": picture})
		result <- err
	}()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := f.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE 'SELECT username FROM users WHERE id=%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("save did not wait for the locked user: %v", err)
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("appearance save did not reach its transaction lock")
		}
	}
	if _, err := blocker.ExecContext(ctx, "UPDATE sessions SET revoked_at=clock_timestamp() WHERE id=$1", secrets.Hash(f.session)); err != nil {
		t.Fatal(err)
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("revoked session saved after normalization", err)
	}
	value, err := f.svc.Appearance(t.Context(), f.user)
	if err != nil || value.Version != 0 || value.Media["avatar"] != nil {
		t.Fatal("revoked session left saved appearance", err)
	}
}
