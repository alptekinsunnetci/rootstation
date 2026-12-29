package panel

import (
	"bytes"
	_ "embed"
	"fmt"
	"strings"

	"codeberg.org/go-pdf/fpdf"
)

//go:embed fonts/DejaVuSans.ttf
var fontRegular []byte

//go:embed fonts/DejaVuSans-Bold.ttf
var fontBold []byte

func hours(sec int64) string { return fmt.Sprintf("%.1f", float64(sec)/3600) }

func gigabytes(b int64) string { return fmt.Sprintf("%.2f GB", float64(b)/1e9) }

// printable replaces characters the PDF library cannot handle, such as emoji.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r > 0xFFFF {
			return '\uFFFD'
		}
		return r
	}, s)
}

func renderPDF(r *report, t *reportTexts) ([]byte, error) {
	name := printable(r.Name)
	p := fpdf.New("P", "mm", "A4", "")
	p.AddUTF8FontFromBytes("dv", "", fontRegular)
	p.AddUTF8FontFromBytes("dv", "B", fontBold)
	p.SetTitle(name+" "+r.From+" / "+r.To, true)
	p.SetMargins(15, 15, 15)
	p.SetAutoPageBreak(true, 18)
	p.SetFooterFunc(func() {
		p.SetY(-14)
		p.SetFont("dv", "", 7)
		p.SetTextColor(100, 100, 100)
		p.CellFormat(150, 5, r.Credit, "", 0, "L", false, 0, "")
		p.CellFormat(30, 5, fmt.Sprint(p.PageNo()), "", 0, "R", false, 0, "")
		p.SetTextColor(0, 0, 0)
	})
	p.AddPage()
	p.SetFont("dv", "B", 16)
	p.MultiCell(180, 8, name, "", "L", false)
	p.SetFont("dv", "", 10)
	p.CellFormat(180, 7, t.title+", "+r.From+" – "+r.To+" ("+r.Timezone+")", "", 1, "L", false, 0, "")
	p.Ln(3)
	avg := "0"
	if r.Total.Sessions > 0 {
		avg = fmt.Sprintf("%.1f "+t.minutes, float64(r.Total.Seconds)/60/float64(r.Total.Sessions))
	}
	for _, kv := range [][2]string{{t.sessions, fmt.Sprint(r.Total.Sessions)}, {t.duration, hours(r.Total.Seconds) + " " + t.hours}, {t.average, avg},
		{t.peak, fmt.Sprint(r.Peak)}, {t.traffic, gigabytes(r.Total.Bytes)}} {
		p.SetFont("dv", "", 10)
		p.CellFormat(50, 6, kv[0], "", 0, "L", false, 0, "")
		p.SetFont("dv", "B", 10)
		p.CellFormat(60, 6, kv[1], "", 1, "L", false, 0, "")
	}
	table := func(title string, g []group) {
		if len(g) == 0 {
			return
		}
		p.Ln(4)
		if p.GetY() > 255 {
			p.AddPage()
		}
		p.SetFont("dv", "B", 11)
		p.CellFormat(180, 7, title, "", 1, "L", false, 0, "")
		p.SetFont("dv", "B", 8)
		p.SetFillColor(235, 235, 238)
		for i, h := range []string{"", t.sessions, t.hour, t.traffic} {
			p.CellFormat([]float64{105, 25, 25, 25}[i], 6, h, "", 0, []string{"L", "R", "R", "R"}[i], true, 0, "")
		}
		p.Ln(-1)
		p.SetFont("dv", "", 8)
		for _, x := range g {
			v := []rune(printable(t.value(x.Value)))
			if len(v) > 60 {
				v = append(v[:59], '…')
			}
			p.CellFormat(105, 5, string(v), "B", 0, "L", false, 0, "")
			p.CellFormat(25, 5, fmt.Sprint(x.Sessions), "B", 0, "R", false, 0, "")
			p.CellFormat(25, 5, hours(x.Seconds), "B", 0, "R", false, 0, "")
			p.CellFormat(25, 5, gigabytes(x.Bytes), "B", 1, "R", false, 0, "")
		}
	}
	days := make([]group, len(r.Days))
	for i, d := range r.Days {
		days[i] = group{d.Date, d.Sessions, d.Seconds, d.Bytes}
	}
	table(t.day, days)
	for _, d := range reportDims {
		table(t.dims[d], r.By[d])
	}
	p.Ln(4)
	p.SetFont("dv", "", 8)
	p.MultiCell(180, 4, fmt.Sprintf(t.note, r.MinGroup, t.other), "", "L", false)
	var b bytes.Buffer
	err := p.Output(&b)
	return b.Bytes(), err
}
