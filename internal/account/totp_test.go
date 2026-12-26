package account

import "testing"

// Bộ mẫu SHA-1 của RFC 6238, lấy 6 số cuối.
func TestTOTPVectors(t *testing.T) {
	sec := b32.EncodeToString([]byte("12345678901234567890"))
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := TOTP(sec, at/totpStep); got != want {
			t.Errorf("%d: %s, muốn %s", at, got, want)
		}
	}
}
