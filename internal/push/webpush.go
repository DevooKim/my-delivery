// Package push sends Web Push messages (RFC 8030) with VAPID (RFC 8292)
// and aes128gcm payload encryption (RFC 8188, RFC 8291) using only the standard library.
package push

import (
	"bytes"
	"context"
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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Subscription is what PushManager.subscribe() returns in the browser.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	P256dh   string `json:"p256dh"`
	Auth     string `json:"auth"`
}

// ErrGone means the push service no longer knows the subscription; delete it.
var ErrGone = errors.New("subscription gone")

var b64 = base64.RawURLEncoding

// decodeB64 accepts base64url or standard base64, padded or not.
func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return b64.DecodeString(s)
}

// ---- VAPID

// Key is the server's VAPID key pair.
type Key struct {
	priv *ecdsa.PrivateKey
}

func NewKey() (*Key, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Key{priv: priv}, nil
}

// ParseKey reads a key written by Encode.
func ParseKey(s string) (*Key, error) {
	raw, err := decodeB64(s)
	if err != nil {
		return nil, err
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return nil, err
	}
	return &Key{priv: priv}, nil
}

// Encode returns the private key as base64url.
func (k *Key) Encode() string {
	raw, _ := k.priv.Bytes()
	return b64.EncodeToString(raw)
}

// PublicKey returns the uncompressed public key as base64url: the browser's applicationServerKey.
func (k *Key) PublicKey() string {
	raw, _ := k.priv.PublicKey.Bytes()
	return b64.EncodeToString(raw)
}

// authorization builds the VAPID Authorization header for an endpoint.
func (k *Key) authorization(endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	header := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, _ := json.Marshal(map[string]any{
		"aud": u.Scheme + "://" + u.Host,
		"exp": now.Add(12 * time.Hour).Unix(),
		"sub": subject,
	})
	signing := header + "." + b64.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, k.priv, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + signing + "." + b64.EncodeToString(sig) + ", k=" + k.PublicKey(), nil
}

// ---- payload encryption (RFC 8291)

const recordSize = 4096

// Encrypt encrypts plaintext for the subscription's keys as one aes128gcm record.
func Encrypt(sub Subscription, plaintext []byte) ([]byte, error) {
	uaPubRaw, err := decodeB64(sub.P256dh)
	if err != nil {
		return nil, fmt.Errorf("p256dh: %w", err)
	}
	authSecret, err := decodeB64(sub.Auth)
	if err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}
	uaPub, err := ecdh.P256().NewPublicKey(uaPubRaw)
	if err != nil {
		return nil, fmt.Errorf("p256dh: %w", err)
	}
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encrypt(uaPub, authSecret, asPriv, salt, plaintext)
}

func encrypt(uaPub *ecdh.PublicKey, authSecret []byte, asPriv *ecdh.PrivateKey, salt, plaintext []byte) ([]byte, error) {
	// header(86) + padding delimiter(1) + GCM tag(16) must fit in one record.
	if len(plaintext) > recordSize-86-17 {
		return nil, errors.New("payload too large")
	}
	secret, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	asPubRaw := asPriv.PublicKey().Bytes()
	keyInfo := "WebPush: info\x00" + string(uaPub.Bytes()) + string(asPubRaw)
	ikm, err := hkdf.Key(sha256.New, secret, authSecret, keyInfo, 32)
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
	var out bytes.Buffer
	out.Write(salt)
	_ = binary.Write(&out, binary.BigEndian, uint32(recordSize))
	out.WriteByte(byte(len(asPubRaw)))
	out.Write(asPubRaw)
	padded := append(append([]byte{}, plaintext...), 0x02) // last-record delimiter
	out.Write(gcm.Seal(nil, nonce, padded, nil))
	return out.Bytes(), nil
}

// ---- sending

// Client sends push messages signed with Key.
type Client struct {
	Key *Key
	// Subject is the VAPID contact: a mailto: or https: URL.
	Subject string
	HTTP    *http.Client
}

// Send delivers payload to one subscription. It returns ErrGone when the
// subscription has expired or was revoked.
func (c *Client) Send(ctx context.Context, sub Subscription, payload []byte, ttl time.Duration) error {
	body, err := Encrypt(sub, payload)
	if err != nil {
		return err
	}
	auth, err := c.Key.authorization(sub.Endpoint, c.Subject, time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(ttl.Seconds())))
	req.Header.Set("Urgency", "normal")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(res.Body, 512))
	switch {
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
		return ErrGone
	case res.StatusCode >= 300:
		return fmt.Errorf("push service: %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// ValidEndpoint reports whether s looks like a push service URL.
func ValidEndpoint(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && len(s) <= 2048
}

// ValidKeys reports whether the subscription's keys decode to the expected sizes.
func ValidKeys(sub Subscription) bool {
	p, err1 := decodeB64(sub.P256dh)
	a, err2 := decodeB64(sub.Auth)
	if err1 != nil || err2 != nil || len(a) != 16 {
		return false
	}
	_, err := ecdh.P256().NewPublicKey(p)
	return err == nil
}
