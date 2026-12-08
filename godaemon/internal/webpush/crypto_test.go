package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func TestEncryptionRoundtripsAndVAPIDHeaderVerifies(t *testing.T) {
	ctx := context.Background()
	ts := freshTestSub(t, "https://push.example/x")
	uaPub, err := b64URL.DecodeString(ts.sub.P256dh)
	if err != nil {
		t.Fatal(err)
	}
	body, err := Encrypt(uaPub, ts.auth, []byte("S3 DON上班 ✅"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := Decrypt(ts.uaSK, ts.auth, body)
	if err != nil {
		t.Fatal(err)
	}
	if string(pt) != "S3 DON上班 ✅" {
		t.Fatalf("decrypted=%q", string(pt))
	}

	dir := t.TempDir()
	lfs := localfs.New()
	sk, err := loadOrCreateKey(ctx, lfs, dir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := VAPIDHeader(sk, "https://push.example:8443/x/y", "https://agm.example.ts.net", 1000)
	if err != nil {
		t.Fatal(err)
	}
	claims, k, err := VerifyVAPIDHeader(h)
	if err != nil {
		t.Fatalf("VerifyVAPIDHeader: %v", err)
	}
	pub, err := PublicKeyB64(sk)
	if err != nil || k != pub {
		t.Fatalf("k=%q pub=%q err=%v", k, pub, err)
	}
	if claims["aud"] != "https://push.example:8443" || fmt.Sprint(claims["exp"]) != "4600" || claims["sub"] != "https://agm.example.ts.net" {
		t.Fatalf("claims=%+v", claims)
	}
	rest, _ := strings.CutPrefix(h, "vapid t=")
	token, _, _ := strings.Cut(rest, ", k=")
	parts := strings.Split(token, ".")
	if parts[0] != b64URL.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) {
		t.Fatalf("header=%q", parts[0])
	}
	if strings.Contains(k, "=") || strings.Contains(parts[2], "=") {
		t.Fatal("base64url must not have padding")
	}
	st, err := os.Stat(vapidPath(dir))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("vapid.json mode=%o err=%v", st.Mode().Perm(), err)
	}
	sk2, err := loadOrCreateKey(ctx, lfs, dir)
	if err != nil {
		t.Fatal(err)
	}
	pub2, _ := PublicKeyB64(sk2)
	if pub2 != k {
		t.Fatalf("reloaded key mismatch: %q vs %q", pub2, k)
	}
}

func TestAppleAudAndSubjectAndReason(t *testing.T) {
	sk, err := GenerateVAPIDKey()
	if err != nil {
		t.Fatal(err)
	}
	h, err := VAPIDHeader(sk, "https://web.push.apple.com/QOabc", FallbackSubject, 5)
	if err != nil {
		t.Fatal(err)
	}
	claims, _, err := VerifyVAPIDHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	if claims["aud"] != "https://web.push.apple.com" || claims["sub"] != FallbackSubject || fmt.Sprint(claims["exp"]) != "3605" {
		t.Fatalf("apple claims=%+v", claims)
	}
	if got := PickSubject("https://cfg.example", "https://o.example"); got != "https://cfg.example" {
		t.Fatalf("PickSubject=%q", got)
	}
	if got := PickSubject("", "https://agm.example.ts.net"); got != "https://agm.example.ts.net" {
		t.Fatalf("PickSubject=%q", got)
	}
	if got := PickSubject("mailto:noreply@agents-manager.invalid", "http://insecure"); got != FallbackSubject {
		t.Fatalf("PickSubject=%q", got)
	}
	if got := PickSubject("", ""); got != FallbackSubject {
		t.Fatalf("PickSubject=%q", got)
	}
	if got := ExtractReason(`{"reason":"BadJwtToken"}`); got != "BadJwtToken" {
		t.Fatalf("ExtractReason=%q", got)
	}
	if got := ExtractReason("plain\nbody"); got != "plainbody" {
		t.Fatalf("ExtractReason=%q", got)
	}
	if got := ExtractReason(strings.Repeat("x", 500)); len([]rune(got)) != ReasonMax {
		t.Fatalf("ExtractReason len=%d", len([]rune(got)))
	}
}

type rustInteropVector struct {
	AuthB64           string `json:"auth_b64"`
	Endpoint          string `json:"endpoint"`
	NowSecs           uint64 `json:"now_secs"`
	Plaintext         string `json:"plaintext"`
	RustCiphertextB64 string `json:"rust_ciphertext_b64"`
	RustVAPIDHeader   string `json:"rust_vapid_header"`
	Subject           string `json:"subject"`
	UAPKB64           string `json:"ua_pk_b64"`
	UASKB64           string `json:"ua_sk_b64"`
	VAPIDPKB64        string `json:"vapid_pk_b64"`
	VAPIDSKB64        string `json:"vapid_sk_b64"`
}

func TestRustInteropDecryptCiphertextAndVerifyVAPID(t *testing.T) {
	raw, err := os.ReadFile("testdata/rust_interop.json")
	if err != nil {
		t.Fatal(err)
	}
	var vec rustInteropVector
	if err := serdejson.Unmarshal(raw, &vec); err != nil {
		t.Fatal(err)
	}

	uaSKRaw, err := b64URL.DecodeString(vec.UASKB64)
	if err != nil {
		t.Fatal(err)
	}
	uaSK, err := ecdh.P256().NewPrivateKey(uaSKRaw)
	if err != nil {
		t.Fatal(err)
	}
	if gotPK := b64URL.EncodeToString(uaSK.PublicKey().Bytes()); gotPK != vec.UAPKB64 {
		t.Fatalf("ua_pk mismatch: go=%q rust=%q", gotPK, vec.UAPKB64)
	}
	auth, err := b64URL.DecodeString(vec.AuthB64)
	if err != nil {
		t.Fatal(err)
	}
	rustCT, err := b64URL.DecodeString(vec.RustCiphertextB64)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := Decrypt(uaSK, auth, rustCT)
	if err != nil {
		t.Fatalf("Go failed to decrypt Rust aes128gcm ciphertext: %v", err)
	}
	if string(pt) != vec.Plaintext {
		t.Fatalf("decrypted=%q, want %q", string(pt), vec.Plaintext)
	}

	vapidSK, err := ParsePrivateKeyB64(vec.VAPIDSKB64)
	if err != nil {
		t.Fatal(err)
	}
	vapidPK, err := PublicKeyB64(vapidSK)
	if err != nil || vapidPK != vec.VAPIDPKB64 {
		t.Fatalf("vapid_pk mismatch: go=%q rust=%q err=%v", vapidPK, vec.VAPIDPKB64, err)
	}
	rustClaims, rustK, err := VerifyVAPIDHeader(vec.RustVAPIDHeader)
	if err != nil {
		t.Fatalf("Go failed to verify Rust VAPID header: %v", err)
	}
	if rustK != vec.VAPIDPKB64 || rustClaims["aud"] != "https://push.example:8443" || rustClaims["sub"] != vec.Subject || fmt.Sprint(rustClaims["exp"]) != fmt.Sprint(vec.NowSecs+VAPIDTTLSecs) {
		t.Fatalf("rust VAPID claims=%+v k=%q", rustClaims, rustK)
	}

	goHeader, err := VAPIDHeader(vapidSK, vec.Endpoint, vec.Subject, vec.NowSecs)
	if err != nil {
		t.Fatal(err)
	}
	goClaims, goK, err := VerifyVAPIDHeader(goHeader)
	if err != nil || goK != vec.VAPIDPKB64 || goClaims["aud"] != rustClaims["aud"] || goClaims["sub"] != rustClaims["sub"] || fmt.Sprint(goClaims["exp"]) != fmt.Sprint(rustClaims["exp"]) {
		t.Fatalf("go VAPID header verify failed: err=%v claims=%+v k=%q", err, goClaims, goK)
	}
	rustTok, _, _ := strings.Cut(strings.TrimPrefix(vec.RustVAPIDHeader, "vapid t="), ", k=")
	goTok, _, _ := strings.Cut(strings.TrimPrefix(goHeader, "vapid t="), ", k=")
	rustParts := strings.Split(rustTok, ".")
	goParts := strings.Split(goTok, ".")
	if rustParts[0] != goParts[0] || rustParts[1] != goParts[1] {
		t.Fatalf("JWT header/claims bytes diverged: rust=%v go=%v", rustParts[:2], goParts[:2])
	}
}

func TestRFC8291Section5DeterministicVector(t *testing.T) {
	uaPub, _ := b64URL.DecodeString("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	uaPrivRaw, _ := b64URL.DecodeString("q1dXqw3raneT1fT_32s38g_k2wG2oY6W5l8z4f9h2c0")
	_ = uaPrivRaw
	asPrivRaw, _ := b64URL.DecodeString("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw")
	auth, _ := b64URL.DecodeString("BTBZMqHH6r4Tts7J_aSIgg")
	salt, _ := b64URL.DecodeString("DGv6ra1nlYgDCS1FRnbzlw")
	wantBody, _ := b64URL.DecodeString("DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")

	asSK, err := ecdh.P256().NewPrivateKey(asPrivRaw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := encryptWith(uaPub, auth, []byte("When I grow up, I want to be a watermelon"), asSK, salt)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, wantBody) {
		t.Fatalf("RFC 8291 §5 ciphertext mismatch:\ngot:  %x\nwant: %x", got, wantBody)
	}
}
