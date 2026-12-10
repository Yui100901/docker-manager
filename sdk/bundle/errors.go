package bundle

import (
	"errors"
	"fmt"
)

// Media errors can be examined with errors.Is without parsing CLI messages.
var (
	ErrChecksum  = errors.New("bundle checksum verification failed")
	ErrSignature = errors.New("bundle signature verification failed")
	// AEAD authentication cannot distinguish a wrong passphrase from modified ciphertext.
	ErrDecryption = errors.New("bundle decryption failed")
	ErrLimit      = errors.New("bundle quota exceeded")
	ErrPart       = errors.New("bundle part missing or invalid")
)

type mediaError struct {
	kind  error
	cause error
}

func (e *mediaError) Error() string        { return e.cause.Error() }
func (e *mediaError) Unwrap() error        { return e.cause }
func (e *mediaError) Is(target error) bool { return target == e.kind }

func mediaErrorf(kind error, format string, args ...any) error {
	return &mediaError{kind: kind, cause: fmt.Errorf(format, args...)}
}
