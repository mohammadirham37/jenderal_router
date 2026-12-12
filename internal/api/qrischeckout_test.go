package api

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
)

// syntheticQRIS membuat payload QRIS palsu dengan CRC yang benar.
func syntheticQRIS() string {
	body := "00020101021226570011ID.EXAMPLE.WWW0118936000000000000000020300000303UMI" +
		"51440014ID.CO.QRIS.WWW0215ID00000000000000303UMI520458125303360540525000" +
		"5802ID5913JENDERAL TEST6007JAKARTA6105101106304"
	return body + fmt.Sprintf("%04X", crc16CCITT(body))
}

// checkoutPage menggambar QR seperti halaman checkout SumoPod: kotak modul
// 1×1, modul terang dan gelap di dua path.
func checkoutPage(t *testing.T, text string) string {
	t.Helper()
	m, err := qrcode.NewQRCodeWriter().Encode(text, gozxing.BarcodeFormat_QR_CODE, 1, 1,
		map[gozxing.EncodeHintType]interface{}{gozxing.EncodeHintType_MARGIN: 0})
	if err != nil {
		t.Fatal(err)
	}
	n := m.GetWidth()
	var light, dark strings.Builder
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			sq := fmt.Sprintf(" M %d %d l 1 0 0 1 -1 0 Z", x, y)
			if m.Get(x, y) {
				dark.WriteString(sq)
			} else {
				light.WriteString(sq)
			}
		}
	}
	return fmt.Sprintf(`<html><body><h1>One-Time Use QR Code</h1><svg id="qrcode" style="width:200px" height="256" viewBox="0 0 %d %d" width="256" xmlns="http://www.w3.org/2000/svg"><path d="%s" fill="#FFFFFF"></path><path d="%s" fill="#000000"></path></svg></body></html>`,
		n, n, light.String(), dark.String())
}

func TestQRISFromCheckoutHTML(t *testing.T) {
	want := syntheticQRIS()
	if !validQRIS(want) {
		t.Fatal("payload sintetis harus sah")
	}
	got, err := qrisFromCheckoutHTML([]byte(checkoutPage(t, want)))
	if err != nil || got != want {
		t.Fatalf("got %q, %v", got, err)
	}
	// QR yang isinya bukan QRIS ditolak
	if _, err := qrisFromCheckoutHTML([]byte(checkoutPage(t, "https://example.com/bukan-qris"))); err == nil {
		t.Fatal("QR non-QRIS harus ditolak")
	}
	if _, err := qrisFromCheckoutHTML([]byte(`<html>tanpa qr</html>`)); err == nil {
		t.Fatal("halaman tanpa SVG harus error")
	}
}

func TestValidQRIS(t *testing.T) {
	ok := syntheticQRIS()
	bad := ok[:len(ok)-4] + "0000"
	if ok[len(ok)-4:] == "0000" {
		bad = ok[:len(ok)-4] + "FFFF"
	}
	for _, c := range []struct {
		s    string
		want bool
	}{{ok, true}, {bad, false}, {"000201" + strings.Repeat("0", 40), false}, {"", false}} {
		if got := validQRIS(c.s); got != c.want {
			t.Fatalf("validQRIS(%q) = %v", c.s, got)
		}
	}
}

func TestCheckoutHostAllowed(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://checkout.pymnt.app/payment-links/abc": true,
		"https://pay.sumopod.com/x":                    true,
		"http://checkout.pymnt.app/x":                  false,
		"https://evil.example/pymnt.app":               false,
		"https://pymnt.app.evil.example/x":             false,
		"https://user@checkout.pymnt.app/x":            false,
	} {
		u, _ := url.Parse(raw)
		if got := checkoutHostAllowed(u); got != want {
			t.Fatalf("%s: %v", raw, got)
		}
	}
}
