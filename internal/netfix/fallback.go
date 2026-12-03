package netfix

// Embedded Mozilla root set, used by crypto/x509 only when the platform
// provides no roots at all (for example a phone without Termux's
// ca-certificates package). It never replaces a working system store.
import _ "golang.org/x/crypto/x509roots/fallback"
