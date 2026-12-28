package age

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	fage "filippo.io/age"
)

func TestDecrypter_Decrypts(t *testing.T) {
	t.Run("hybrid", func(t *testing.T) {
		id, err := fage.GenerateHybridIdentity()
		if err != nil {
			t.Fatal(err)
		}
		testDecrypts(t, id.String(), id.Recipient())
	})
	t.Run("legacy X25519", func(t *testing.T) {
		// Public test-only identity from filippo.io/age v1.4.0 age_test.go.
		// Preserve decryption of existing identities without generating new legacy keys.
		id, err := fage.ParseX25519Identity("AGE-SECRET-KEY-184JMZMVQH3E6U0PSL869004Y3U2NYV7R30EU99CSEDNPH02YUVFSZW44VU")
		if err != nil {
			t.Fatal(err)
		}
		testDecrypts(t, id.String(), id.Recipient())
	})
}

func testDecrypts(t *testing.T, identity string, recipient fage.Recipient) {
	t.Helper()
	var ciphertext bytes.Buffer
	w, err := fage.Encrypt(&ciphertext, recipient)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write([]byte("s3cret")); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	body := base64.StdEncoding.EncodeToString(ciphertext.Bytes())
	dec, err := NewDecrypter(strings.NewReader(identity))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := dec(context.Background(), body)
	if err != nil || plain != "s3cret" {
		t.Fatalf("%q %v", plain, err)
	}
	other, err := fage.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := NewDecrypter(strings.NewReader(other.String()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrong(context.Background(), body); err == nil {
		t.Fatal("accepted wrong identity")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := dec(ctx, body); err == nil {
		t.Fatal("ignored cancellation")
	}
}
func TestDecrypter_BadInput(t *testing.T) {
	if _, err := NewDecrypter(strings.NewReader("")); err == nil {
		t.Fatal("accepted empty identities")
	}
	id, err := fage.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	dec, err := NewDecrypter(strings.NewReader(id.String()))
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"!!", base64.StdEncoding.EncodeToString(make([]byte, 65537))} {
		if _, err := dec(context.Background(), body); err == nil {
			t.Fatal("accepted invalid input")
		}
	}
}
