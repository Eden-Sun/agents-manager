package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	FallbackSubject   = "mailto:noreply@example.com"
	VAPIDTTLSecs      = uint64(3600)
	ReasonMax         = 120
	aes128GCMRecordRS = uint32(4096)
)

var b64URL = base64.RawURLEncoding

func PickSubject(configured, origin string) string {
	valid := func(s string) bool {
		s = strings.TrimSpace(s)
		if s == "" {
			return false
		}
		var ok bool
		if rest, isMailto := strings.CutPrefix(s, "mailto:"); isMailto {
			ok = strings.Contains(rest, "@") && !strings.ContainsFunc(rest, unicode.IsSpace)
		} else {
			u, err := url.Parse(s)
			ok = err == nil && u.Scheme == "https" && u.Hostname() != ""
		}
		return ok && !strings.Contains(strings.ToLower(s), ".invalid")
	}
	for _, cand := range []string{configured, origin} {
		cand = strings.TrimSpace(cand)
		if valid(cand) {
			return cand
		}
	}
	return FallbackSubject
}

func ExtractReason(body string) string {
	raw := strings.TrimSpace(body)
	if v, err := serdejson.DecodeAny(body); err == nil {
		if m, ok := v.(map[string]any); ok {
			if r, ok := m["reason"].(string); ok {
				raw = r
			}
		}
	}
	var out strings.Builder
	count := 0
	for _, r := range raw {
		if unicode.IsControl(r) {
			continue
		}
		if count >= ReasonMax {
			break
		}
		out.WriteRune(r)
		count++
	}
	return out.String()
}

func IsAppleEndpoint(endpoint string) bool {
	return strings.HasPrefix(endpoint, "https://web.push.apple.com/")
}

func GenerateVAPIDKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

func PrivateKeyToB64(sk *ecdsa.PrivateKey) (string, error) {
	ek, err := sk.ECDH()
	if err != nil {
		return "", err
	}
	return b64URL.EncodeToString(ek.Bytes()), nil
}

func ParsePrivateKeyB64(encoded string) (*ecdsa.PrivateKey, error) {
	raw, err := b64URL.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		return nil, err
	}
	return ParsePrivateKeyBytes(raw)
}

func ParsePrivateKeyBytes(raw []byte) (*ecdsa.PrivateKey, error) {
	return ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
}

func PublicKeyB64(sk *ecdsa.PrivateKey) (string, error) {
	ek, err := sk.ECDH()
	if err != nil {
		return "", err
	}
	return b64URL.EncodeToString(ek.PublicKey().Bytes()), nil
}

func ParsePublicKeySEC1(sec1 []byte) (*ecdh.PublicKey, error) {
	if len(sec1) != 65 || sec1[0] != 0x04 {
		return nil, errors.New("bad p256dh: expected 65-byte uncompressed SEC1 point")
	}
	pk, err := ecdh.P256().NewPublicKey(sec1)
	if err != nil {
		return nil, fmt.Errorf("bad p256dh: %w", err)
	}
	return pk, nil
}

func Encrypt(uaPublic, auth, plaintext []byte) ([]byte, error) {
	asSecret, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	return encryptWith(uaPublic, auth, plaintext, asSecret, salt)
}

func encryptWith(uaPublic, auth, plaintext []byte, asSecret *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	uaPK, err := ParsePublicKeySEC1(uaPublic)
	if err != nil {
		return nil, err
	}
	if len(auth) != 16 {
		return nil, errors.New("bad auth: expected 16 bytes")
	}
	if len(salt) != 16 {
		return nil, errors.New("bad salt: expected 16 bytes")
	}
	asPublic := asSecret.PublicKey().Bytes()
	shared, err := asSecret.ECDH(uaPK)
	if err != nil {
		return nil, fmt.Errorf("ecdh: %w", err)
	}
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPublic)+len(asPublic))
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPublic...)
	keyInfo = append(keyInfo, asPublic...)
	prkIKM, err := hkdf.Extract(sha256.New, shared, auth)
	if err != nil {
		return nil, fmt.Errorf("hkdf extract ikm: %w", err)
	}
	ikm, err := hkdf.Expand(sha256.New, prkIKM, string(keyInfo), 32)
	if err != nil {
		return nil, fmt.Errorf("hkdf expand ikm: %w", err)
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, fmt.Errorf("hkdf extract cek: %w", err)
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, fmt.Errorf("hkdf expand cek: %w", err)
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, fmt.Errorf("hkdf expand nonce: %w", err)
	}
	data := make([]byte, len(plaintext)+1)
	copy(data, plaintext)
	data[len(plaintext)] = 0x02
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, fmt.Errorf("aes key: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("aes-gcm: %w", err)
	}
	ct := gcm.Seal(nil, nonce, data, nil)
	body := make([]byte, 0, 16+4+1+len(asPublic)+len(ct))
	body = append(body, salt...)
	body = binary.BigEndian.AppendUint32(body, aes128GCMRecordRS)
	body = append(body, byte(len(asPublic)))
	body = append(body, asPublic...)
	body = append(body, ct...)
	return body, nil
}

func Decrypt(uaSecret *ecdh.PrivateKey, auth, body []byte) ([]byte, error) {
	if len(auth) != 16 {
		return nil, errors.New("bad auth: expected 16 bytes")
	}
	if len(body) < 21 {
		return nil, errors.New("aes128gcm body too short")
	}
	salt := body[:16]
	idLen := int(body[20])
	if len(body) < 21+idLen {
		return nil, errors.New("aes128gcm header truncated")
	}
	asPublic := body[21 : 21+idLen]
	ct := body[21+idLen:]
	asPK, err := ParsePublicKeySEC1(asPublic)
	if err != nil {
		return nil, err
	}
	uaPublic := uaSecret.PublicKey().Bytes()
	shared, err := uaSecret.ECDH(asPK)
	if err != nil {
		return nil, fmt.Errorf("ecdh: %w", err)
	}
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPublic)+len(asPublic))
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPublic...)
	keyInfo = append(keyInfo, asPublic...)
	prkIKM, err := hkdf.Extract(sha256.New, shared, auth)
	if err != nil {
		return nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkIKM, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, err
	}
	if len(pt) == 0 || pt[len(pt)-1] != 0x02 {
		return nil, errors.New("missing aes128gcm padding delimiter 0x02")
	}
	return slices.Clone(pt[:len(pt)-1]), nil
}

type vapidClaims struct {
	Aud string `json:"aud"`
	Exp uint64 `json:"exp"`
	Sub string `json:"sub"`
}

func endpointAudience(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	host := u.Hostname()
	if u.Scheme == "" || host == "" {
		return "", errors.New("endpoint has no host")
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	aud := u.Scheme + "://" + host
	port := u.Port()
	if port != "" && !((u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80")) {
		aud += ":" + port
	}
	return aud, nil
}

func VAPIDHeader(sk *ecdsa.PrivateKey, endpoint, subject string, nowSecs uint64) (string, error) {
	aud, err := endpointAudience(endpoint)
	if err != nil {
		return "", err
	}
	head := b64URL.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claimsJSON, err := serdejson.MarshalString(vapidClaims{
		Aud: aud,
		Exp: nowSecs + VAPIDTTLSecs,
		Sub: subject,
	})
	if err != nil {
		return "", err
	}
	claims := b64URL.EncodeToString([]byte(claimsJSON))
	signingInput := head + "." + claims
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, sk, digest[:])
	if err != nil {
		return "", err
	}
	var rawSig [64]byte
	r.FillBytes(rawSig[:32])
	s.FillBytes(rawSig[32:])
	pubB64, err := PublicKeyB64(sk)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("vapid t=%s.%s, k=%s", signingInput, b64URL.EncodeToString(rawSig[:]), pubB64), nil
}

func VerifyVAPIDHeader(header string) (claims map[string]any, pubKeyB64 string, err error) {
	rest, ok := strings.CutPrefix(header, "vapid t=")
	if !ok {
		return nil, "", errors.New("missing vapid t= prefix")
	}
	token, k, ok := strings.Cut(rest, ", k=")
	if !ok {
		return nil, "", errors.New("missing , k= suffix")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, "", errors.New("invalid JWT segment count")
	}
	sigBytes, err := b64URL.DecodeString(parts[2])
	if err != nil || len(sigBytes) != 64 {
		return nil, "", errors.New("invalid raw ES256 signature")
	}
	pubBytes, err := b64URL.DecodeString(k)
	if err != nil {
		return nil, "", err
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubBytes)
	if err != nil {
		return nil, "", err
	}
	signingInput := parts[0] + "." + parts[1]
	digest := sha256.Sum256([]byte(signingInput))
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return nil, "", errors.New("ES256 signature verification failed")
	}
	claimsRaw, err := b64URL.DecodeString(parts[1])
	if err != nil {
		return nil, "", err
	}
	v, err := serdejson.DecodeAny(string(claimsRaw))
	if err != nil {
		return nil, "", err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, "", errors.New("claims is not JSON object")
	}
	return m, k, nil
}
