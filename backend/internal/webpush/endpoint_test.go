package webpush

import "testing"

func TestValidEndpoint(t *testing.T) {
	allowed := []string{
		"https://fcm.googleapis.com/fcm/send/abc:def",
		"https://FCM.googleapis.com/fcm/send/abc",
		"https://jmt17.google.com/fcm/send/abc",
		"https://web.push.apple.com/QGx",
		"https://updates.push.services.mozilla.com/wpush/v2/gAAA",
		"https://wns2-par02p.notify.windows.com/w/?token=abc",
	}
	for _, e := range allowed {
		if err := ValidEndpoint(e); err != nil {
			t.Errorf("%s refused: %v", e, err)
		}
	}
	refused := []string{
		"http://fcm.googleapis.com/fcm/send/abc",
		"https://fcm.googleapis.com:443/fcm/send/abc",
		"https://fcm.googleapis.com:/fcm/send/abc",
		"https://user:pw@fcm.googleapis.com/fcm/send/abc",
		"https://fcm.googleapis.com",
		"https://fcm.googleapis.com/",
		"https://google.com/x",
		"https://script.google.com/macros/s/x",
		"https://jmt.google.com/x",
		"https://jmt1.google.com.evil.example/x",
		"https://push.apple.com/x",
		"https://evilpush.apple.com/x",
		"https://.push.apple.com/x",
		"https://a..push.apple.com/x",
		"https://fcm.googleapis.com.evil.example/x",
		"https://169.254.169.254/latest/meta-data",
		"https://[::1]/x",
		"https://x/%zz",
		"fcm.googleapis.com/fcm/send/abc",
	}
	for _, e := range refused {
		if err := ValidEndpoint(e); err == nil {
			t.Errorf("%s accepted", e)
		}
	}
}
