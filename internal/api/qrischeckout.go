package api

// SumoPod tidak menaruh payload QRIS di respons pembuatan pembayaran
// (payment_code kosong; hanya payment_link_url). Halaman checkout mereka
// menggambar QR sebagai SVG berisi kotak modul 1×1, jadi router membaca
// SVG itu, men-decode QR-nya dan memeriksa payload QRIS (awalan EMVCo +
// CRC) sebelum dipakai. Gagal di langkah mana pun = desktop menampilkan
// tombol halaman pembayaran seperti sebelumnya.

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
)

var (
	reQRSVG    = regexp.MustCompile(`(?s)<svg[^>]*id="qrcode"[^>]*>(.*?)</svg>`)
	reViewBox  = regexp.MustCompile(`viewBox="0 0 (\d+) (\d+)"`)
	reDarkPath = regexp.MustCompile(`<path d="([^"]*)" fill="#000000"`)
	reModule   = regexp.MustCompile(`M\s*(\d+)\s+(\d+)\s*l\s*1\s+0\s+0\s+1\s+-1\s+0\s*Z`)
)

// checkoutHostAllowed membatasi halaman yang diambil ke domain checkout
// SumoPod (https saja).
func checkoutHostAllowed(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "pymnt.app" || strings.HasSuffix(h, ".pymnt.app") ||
		h == "sumopod.com" || strings.HasSuffix(h, ".sumopod.com")
}

var checkoutHTTP = &http.Client{
	Timeout: 12 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !checkoutHostAllowed(req.URL) {
			return errors.New("redirect checkout tidak diizinkan")
		}
		return nil
	},
}

// checkoutQRIS mengambil payload QRIS dari halaman checkout SumoPod.
func checkoutQRIS(ctx context.Context, pageURL string) (string, error) {
	u, err := url.Parse(pageURL)
	if err != nil || !checkoutHostAllowed(u) {
		return "", errors.New("URL checkout tidak diizinkan")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/html")
	resp, err := checkoutHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("halaman checkout HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	return qrisFromCheckoutHTML(body)
}

// qrisFromCheckoutHTML men-decode SVG QR (id="qrcode") di halaman checkout.
func qrisFromCheckoutHTML(page []byte) (string, error) {
	svg := reQRSVG.Find(page)
	if svg == nil {
		return "", errors.New("SVG QR tidak ditemukan")
	}
	vb := reViewBox.FindSubmatch(svg)
	dark := reDarkPath.FindSubmatch(svg)
	if vb == nil || dark == nil {
		return "", errors.New("format SVG QR tidak dikenal")
	}
	n, _ := strconv.Atoi(string(vb[1]))
	if n < 21 || n > 177 {
		return "", errors.New("ukuran QR tidak wajar")
	}
	const scale, quiet = 4, 4
	side := (n + 2*quiet) * scale
	img := image.NewGray(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	mods := reModule.FindAllSubmatch(dark[1], -1)
	if len(mods) == 0 {
		return "", errors.New("SVG QR tanpa modul")
	}
	for _, m := range mods {
		x, _ := strconv.Atoi(string(m[1]))
		y, _ := strconv.Atoi(string(m[2]))
		if x >= n || y >= n {
			return "", errors.New("modul QR di luar viewBox")
		}
		for dy := 0; dy < scale; dy++ {
			for dx := 0; dx < scale; dx++ {
				img.SetGray((x+quiet)*scale+dx, (y+quiet)*scale+dy, color.Gray{})
			}
		}
	}
	bmp, err := gozxing.NewBinaryBitmapFromImage(img)
	if err != nil {
		return "", err
	}
	res, err := qrcode.NewQRCodeReader().Decode(bmp, map[gozxing.DecodeHintType]interface{}{gozxing.DecodeHintType_PURE_BARCODE: true})
	if err != nil {
		return "", fmt.Errorf("decode QR: %w", err)
	}
	text := strings.TrimSpace(res.GetText())
	if !validQRIS(text) {
		return "", errors.New("isi QR bukan payload QRIS yang sah")
	}
	return text, nil
}

// validQRIS memeriksa awalan EMVCo ("000201") dan CRC16/CCITT-FALSE di
// tag 63 (empat digit hex terakhir).
func validQRIS(s string) bool {
	if len(s) < 40 || len(s) > 512 || !strings.HasPrefix(s, "000201") {
		return false
	}
	body, crc := s[:len(s)-4], s[len(s)-4:]
	if !strings.HasSuffix(body, "6304") {
		return false
	}
	want, err := strconv.ParseUint(crc, 16, 16)
	if err != nil {
		return false
	}
	return uint64(crc16CCITT(body)) == want
}

func crc16CCITT(s string) uint16 {
	crc := uint16(0xFFFF)
	for i := 0; i < len(s); i++ {
		crc ^= uint16(s[i]) << 8
		for b := 0; b < 8; b++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// checkoutAttempts membatasi pengambilan ulang untuk order yang QR-nya
// belum didapat (desktop mem-poll detail order beberapa detik sekali).
var checkoutAttempts = struct {
	sync.Mutex
	last map[string]time.Time
}{last: map[string]time.Time{}}

func checkoutAttemptAllowed(orderID string, now time.Time) bool {
	checkoutAttempts.Lock()
	defer checkoutAttempts.Unlock()
	for id, t := range checkoutAttempts.last {
		if now.Sub(t) > time.Hour {
			delete(checkoutAttempts.last, id)
		}
	}
	if t, ok := checkoutAttempts.last[orderID]; ok && now.Sub(t) < time.Minute {
		return false
	}
	checkoutAttempts.last[orderID] = now
	return true
}
