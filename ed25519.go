package veiled

import (
	"crypto/ed25519"
	"encoding/hex"
	"io"
	"net/http"
)

func VerifyInteractionSignature(publicKeyHex, timestamp string, body []byte, signatureHex string) bool {
	if publicKeyHex == "" || timestamp == "" || signatureHex == "" {
		return false
	}
	pubKey, err := hex.DecodeString(publicKeyHex)
	if err != nil || len(pubKey) != ed25519.PublicKeySize {
		return false
	}
	sig, err := hex.DecodeString(signatureHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	msg := make([]byte, len(timestamp)+len(body))
	copy(msg, timestamp)
	copy(msg[len(timestamp):], body)
	return ed25519.Verify(ed25519.PublicKey(pubKey), msg, sig)
}

func VerifyInteractionRequest(r *http.Request, publicKeyHex string) ([]byte, bool) {
	if r == nil || r.Body == nil {
		return nil, false
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, false
	}
	sig := r.Header.Get("X-Signature-Ed25519")
	ts := r.Header.Get("X-Signature-Timestamp")
	return body, VerifyInteractionSignature(publicKeyHex, ts, body, sig)
}
