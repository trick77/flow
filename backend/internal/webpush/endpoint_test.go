package webpush

import "testing"

func TestValidEndpoint(t *testing.T) {
	for _, e := range []string{
		"https://fcm.googleapis.com/fcm/send/abc:def",
		"https://web.push.apple.com/QGx",
		"https://updates.push.services.mozilla.com/wpush/v2/gAAA",
	} {
		if err := ValidEndpoint(e); err != nil {
			t.Errorf("%s refused: %v", e, err)
		}
	}
	for _, e := range []string{
		"http://fcm.googleapis.com/fcm/send/abc",
		"https://script.google.com/macros/s/x",
		"https://fcm.googleapis.com.evil.example/x",
		"https://169.254.169.254/latest/meta-data",
	} {
		if err := ValidEndpoint(e); err == nil {
			t.Errorf("%s accepted", e)
		}
	}
}
