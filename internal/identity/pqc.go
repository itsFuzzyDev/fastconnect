package identity

import "crypto/tls"

// PQCurvePreferences lists the key exchanges fastconnect offers. The three
// hybrid ML-KEM groups come first, with classical groups as fallback for peers
// that do not support them. Go intersects this list with its default groups.
// GODEBUG=tlsmlkem=0 or tlssecpmlkem=0 removes the hybrid groups, so keep those
// settings off the hub, environment, and device hosts.
func PQCurvePreferences() []tls.CurveID {
	return []tls.CurveID{
		tls.X25519MLKEM768,
		tls.SecP256r1MLKEM768,
		tls.SecP384r1MLKEM1024,
		tls.X25519,
		tls.CurveP256,
		tls.CurveP384,
		tls.CurveP521,
	}
}
