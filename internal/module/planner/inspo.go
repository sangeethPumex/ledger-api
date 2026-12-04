package planner

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/httpx"
)

type Inspo struct {
	ID        bson.ObjectID `bson:"_id" json:"id"`
	Title     string        `bson:"title" json:"title"`
	URL       string        `bson:"url" json:"url"`
	ImageURL  string        `bson:"imageUrl" json:"imageUrl"`
	Tags      []string      `bson:"tags" json:"tags"`
	Event     *string       `bson:"event" json:"event"`
	Favourite bool          `bson:"favourite" json:"favourite"`
	Notes     string        `bson:"notes" json:"notes"`
}

// tags are stored trimmed, lower case and once each.
func tags(raw json.RawMessage) (any, bool) {
	var v []string
	if isNull(raw) || json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	out := []string{}
	for _, t := range v {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out, true
}

func (s store) inspo() resource[Inspo] {
	return resource[Inspo]{
		store: s, coll: "inspo", noun: "inspiration", required: "title",
		fields: map[string]field{"title": name, "url": text, "imageUrl": text, "tags": tags,
			"event": nullable(oneOf("wedding", "reception")), "favourite": boolean, "notes": text},
		sort:     bson.D{{Key: "createdAt", Value: -1}},
		defaults: bson.M{"url": "", "imageUrl": "", "tags": []string{}, "favourite": false, "notes": ""},
		finish: func(_ context.Context, rows []Inspo) error {
			for i := range rows {
				if rows[i].Tags == nil {
					rows[i].Tags = []string{}
				}
			}
			return nil
		},
	}
}

// Ranges that are not private by Go's definition but still do not belong to the public internet.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
}

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() &&
		!slices.ContainsFunc(reserved, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// previewClient fetches links people paste. The address is checked as each connection is made, so neither a redirect
// nor a name that resolves differently the second time can reach the server's own network. No proxy, for the same reason.
var previewClient = &http.Client{
	Timeout: 5 * time.Second,
	Transport: &http.Transport{DialContext: (&net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !public(ap.Addr()) {
			return errors.New("that address cannot be previewed")
		}
		return nil
	}}).DialContext},
}

var (
	metaTag  = regexp.MustCompile(`(?is)<meta\s[^>]*>`)
	metaAttr = regexp.MustCompile(`(?is)(property|name|content)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	titleTag = regexp.MustCompile(`(?is)<title[^>]*>([^<]*)</title>`)
)

// parsePreview reads the OpenGraph (or Twitter) title and image; the image is made absolute against base.
func parsePreview(page string, base *url.URL) (title, image string) {
	meta := map[string]string{}
	for _, tag := range metaTag.FindAllString(page, -1) {
		attrs := map[string]string{}
		for _, a := range metaAttr.FindAllStringSubmatch(tag, -1) {
			attrs[strings.ToLower(a[1])] = a[2] + a[3]
		}
		key := strings.ToLower(attrs["property"])
		if key == "" {
			key = strings.ToLower(attrs["name"])
		}
		if key != "" && meta[key] == "" {
			meta[key] = html.UnescapeString(attrs["content"])
		}
	}
	first := func(keys ...string) string {
		for _, k := range keys {
			if meta[k] != "" {
				return meta[k]
			}
		}
		return ""
	}
	title = first("og:title", "twitter:title")
	if m := titleTag.FindStringSubmatch(page); title == "" && m != nil {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	}
	if v := first("og:image", "twitter:image"); v != "" {
		if u, err := base.Parse(v); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			image = u.String()
		}
	}
	return title, image
}

// preview never fails on an unreachable page: the fields just come back empty.
func (s store) preview(w http.ResponseWriter, r *http.Request, _ Person) error {
	var in struct {
		URL string `json:"url"`
	}
	if !httpx.Decode(w, r, &in) {
		return nil
	}
	u, err := url.Parse(in.URL)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return invalid("Enter a valid URL")
	}
	var title, image string
	req, err := http.NewRequestWithContext(r.Context(), "GET", u.String(), nil)
	if err != nil {
		return invalid("Enter a valid URL")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; WeddingPlannerBot/1.0)")
	req.Header.Set("Accept", "text/html")
	if res, err := previewClient.Do(req); err == nil {
		defer res.Body.Close()
		if res.StatusCode == 200 && strings.Contains(res.Header.Get("Content-Type"), "text/html") {
			page, _ := io.ReadAll(io.LimitReader(res.Body, 512<<10)) // a cut-off page still has its head
			title, image = parsePreview(string(page), res.Request.URL)
		}
	}
	writeJSON(w, 200, map[string]string{"title": title, "imageUrl": image})
	return nil
}
