package push

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decodeB64(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 8291 Appendix A.
func TestEncryptRFCVector(t *testing.T) {
	asPriv, err := ecdh.P256().NewPrivateKey(mustB64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	uaPub, err := ecdh.P256().NewPublicKey(mustB64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := encrypt(uaPub, mustB64(t, "BTBZMqHH6r4Tts7J_aSIgg"), asPriv, mustB64(t, "DGv6ra1nlYgDCS1FRnbzlw"),
		[]byte("When I grow up, I want to be a watermelon"))
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64.EncodeToString(got) != want {
		t.Fatalf("ciphertext mismatch\n got %s\nwant %s", b64.EncodeToString(got), want)
	}
}

// decrypt is the user agent's side, used to check Encrypt end to end.
func decrypt(t *testing.T, uaPriv *ecdh.PrivateKey, authSecret, body []byte) []byte {
	t.Helper()
	salt, idlen := body[:16], int(body[20])
	asPub, err := ecdh.P256().NewPublicKey(body[21 : 21+idlen])
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := uaPriv.ECDH(asPub)
	ikm, _ := hkdf.Key(sha256.New, secret, authSecret, "WebPush: info\x00"+string(uaPriv.PublicKey().Bytes())+string(asPub.Bytes()), 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain[len(plain)-1] != 0x02 {
		t.Fatal("missing delimiter")
	}
	return plain[:len(plain)-1]
}

func TestSendRoundTrip(t *testing.T) {
	uaPriv, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	// Key survives Encode/ParseKey.
	key2, err := ParseKey(key.Encode())
	if err != nil || key2.PublicKey() != key.PublicKey() {
		t.Fatalf("parse key: %v", err)
	}

	var gotBody []byte
	var gotAuth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		if r.URL.Path == "/gone" {
			w.WriteHeader(http.StatusGone)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	sub := Subscription{Endpoint: srv.URL + "/ok", P256dh: b64.EncodeToString(uaPriv.PublicKey().Bytes()), Auth: b64.EncodeToString(auth)}
	if !ValidKeys(sub) || !ValidEndpoint(sub.Endpoint) {
		t.Fatal("subscription should be valid")
	}
	c := &Client{Key: key2, Subject: "mailto:user@example.com", HTTP: srv.Client()}
	if err := c.Send(context.Background(), sub, []byte(`{"title":"안녕"}`), time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := string(decrypt(t, uaPriv, auth, gotBody)); got != `{"title":"안녕"}` {
		t.Fatalf("payload %q", got)
	}

	// VAPID JWT verifies against the public key and names the push service origin.
	tok := strings.TrimPrefix(strings.SplitN(gotAuth, ", ", 2)[0], "vapid t=")
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt %q", tok)
	}
	sig := mustB64(t, parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.priv.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("bad VAPID signature")
	}
	var claims struct{ Aud, Sub string }
	json.Unmarshal(mustB64(t, parts[1]), &claims)
	if claims.Aud != srv.URL || claims.Sub != "mailto:user@example.com" {
		t.Fatalf("claims %+v", claims)
	}

	sub.Endpoint = srv.URL + "/gone"
	if err := c.Send(context.Background(), sub, []byte("x"), time.Hour); err != ErrGone {
		t.Fatalf("want ErrGone, got %v", err)
	}
}
