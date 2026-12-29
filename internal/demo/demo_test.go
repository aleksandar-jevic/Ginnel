package demo

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The story of the demo: a payment with a voucher fails, the shop is fixed, and
// the same message works. An order that is reported twice counts once.
func TestTheBugAndItsFix(t *testing.T) {
	shop := NewShop().Handler()
	send := func(method, path, body, signature string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Tillpost-Signature", signature)
		w := httptest.NewRecorder()
		shop.ServeHTTP(w, r)
		return w
	}
	plain := `{"order":"P-1","amount":500}`
	voucher := `{"order":"P-2","amount":500,"voucher":{"code":"WINTER","amount":200}}`
	expect := func(w *httptest.ResponseRecorder, status int, text string) {
		t.Helper()
		if w.Code != status || !strings.Contains(w.Body.String(), text) {
			t.Errorf("got %d %s", w.Code, w.Body)
		}
	}
	const hook = "/webhooks/payments"
	expect(send("POST", hook, plain, sign([]byte(plain))), http.StatusOK, `"seen_before":false`)
	expect(send("POST", hook, plain, sign([]byte(plain))), http.StatusOK, `"seen_before":true`)
	expect(send("POST", hook, plain, sign([]byte(voucher))), http.StatusUnauthorized, "signature")
	expect(send("POST", hook, voucher, sign([]byte(voucher))), http.StatusInternalServerError, "cannot unmarshal object")
	expect(send("PUT", "/api/fix", `{"fixed":true}`, ""), http.StatusOK, "true")
	expect(send("POST", hook, voucher, sign([]byte(voucher))), http.StatusOK, `"P-2"`)
	expect(send("POST", hook, plain, sign([]byte(plain))), http.StatusOK, `"seen_before":true`)
}
