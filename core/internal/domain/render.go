package domain

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// TemplateVersion identifies the Indonesian confirmation template.
const TemplateVersion = "id-2"

// Names resolves ids to display names for rendering.
type Names struct {
	Agent     string
	Merchants map[uuid.UUID]string
}

var wib = time.FixedZone("WIB", 7*3600)

var bulan = [...]string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli",
	"Agustus", "September", "Oktober", "November", "Desember"}

// FormatRupiah formats 200000 as "Rp200.000".
func FormatRupiah(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := strconv.FormatInt(v, 10)
	var b strings.Builder
	for i, ch := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(ch)
	}
	if neg {
		return "-Rp" + b.String()
	}
	return "Rp" + b.String()
}

// FormatWIB formats a time as "1 Desember 2026 pukul 16.00 WIB".
func FormatWIB(t time.Time) string {
	t = t.In(wib)
	return fmt.Sprintf("%d %s %d pukul %02d.%02d WIB", t.Day(), bulan[t.Month()-1], t.Year(), t.Hour(), t.Minute())
}

// JoinAtau joins items Indonesian-style: "A", "A atau B", "A, B, atau C".
func JoinAtau(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " atau " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + ", atau " + items[len(items)-1]
}

// RenderMandate produces the exact Indonesian text the human confirms. No LLM; fixed template.
func RenderMandate(d Draft, n Names) string {
	d = d.Normalize()
	merchants := make([]string, 0, len(d.MerchantAllowlist))
	for _, id := range d.MerchantAllowlist {
		name := n.Merchants[id]
		if name == "" {
			name = id.String()
		}
		merchants = append(merchants, name)
	}
	sort.Strings(merchants)
	cats := make([]string, 0, len(d.CategoryAllowlist))
	for _, c := range d.CategoryAllowlist {
		cats = append(cats, c.Label())
	}
	kali := "1 kali"
	if d.MaxUses != 1 {
		kali = strconv.Itoa(d.MaxUses) + " kali"
	}
	return fmt.Sprintf("Anda mengizinkan agen \"%s\" untuk membayar paling banyak %s, "+
		"maksimal %s per transaksi dan %s total, hanya di %s, hanya untuk kategori %s, "+
		"dikirim hanya ke alamat \"%s\", mulai %s sampai %s.",
		n.Agent, kali, FormatRupiah(d.AmountCapIDR), FormatRupiah(d.TotalCapIDR),
		JoinAtau(merchants), JoinAtau(cats), d.DeliveryAddress, FormatWIB(d.ValidFrom), FormatWIB(d.ValidUntil))
}

// TextSHA256 hashes rendered text (UTF-8).
func TextSHA256(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }
