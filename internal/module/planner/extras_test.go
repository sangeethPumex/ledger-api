package planner

import (
	"bytes"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestPreview(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "::1", "::", "fd00::1", "fe80::1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "64:ff9b::a9fe:a9fe", "224.0.0.1"} {
		if public(netip.MustParseAddr(ip)) {
			t.Error("allowed", ip)
		}
	}
	if !public(netip.MustParseAddr("93.184.216.34")) || !public(netip.MustParseAddr("2606:4700::1111")) {
		t.Error("refused a public address")
	}
	if _, err := previewClient.Get("http://127.0.0.1:1/"); err == nil || !strings.Contains(err.Error(), "cannot be previewed") {
		t.Error(err)
	}
	base, _ := url.Parse("https://x.test/a/b")
	title, image := parsePreview(`<title>Plain</title><meta content="Tom &amp; Jerry's" property="og:title"><meta name='twitter:image' content='/i.png'>`, base)
	if title != "Tom & Jerry's" || image != "https://x.test/i.png" {
		t.Error(title, image)
	}
	if title, image := parsePreview(`<TITLE> Plain </TITLE><meta property="og:image" content="javascript:alert(1)">`, base); title != "Plain" || image != "" {
		t.Error(title, image)
	}
}

func TestExportFiles(t *testing.T) {
	sheets := []sheet{{"Settings", [][]any{{"Couple", "A & B"}}}, {"Guests", [][]any{{"Name", "Phone", "Adults"}, {"=1+1", "+91 98470", 2}}}}
	var c bytes.Buffer
	if err := writeCSV(&c, sheets); err != nil {
		t.Fatal(err)
	}
	if want := "# Settings\r\nCouple,A & B\r\n\r\n# Guests\r\nName,Phone,Adults\r\n'=1+1,+91 98470,2\r\n"; c.String() != want {
		t.Errorf("%q", c.String())
	}
	var x bytes.Buffer
	if err := writeXLSX(&x, sheets); err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(&x)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := f.GetRows("Guests")
	if formula, _ := f.GetCellFormula("Guests", "A2"); err != nil || len(rows) != 2 || rows[1][0] != "=1+1" || formula != "" {
		t.Error(rows, formula, err)
	}
}
