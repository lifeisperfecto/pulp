package pulp

import (
	"encoding/xml"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	relThumbnail   = "http://opds-spec.org/image/thumbnail"
	relAcquisition = "http://opds-spec.org/acquisition"
	relPageStream  = "http://vaemendis.net/opds-pse/stream"
)

const (
	mimeAcquisition = mimeAtom + ";kind=acquisition"
	mimeAtom        = "application/atom+xml"
	mimeJpeg        = "image/jpeg"
	mimeNavigation  = mimeAtom + ";kind=navigation"
	mimeOpenSearch  = "application/opensearchdescription+xml"
)

const opdsRoot = "/opds/v1.2"

const opdsSearch = `<OpenSearchDescription xmlns="http://a9.com/-/spec/opensearch/1.1/">
  <ShortName>Pulp</ShortName>
  <Description>Search series titles</Description>
  <Url template="` + opdsRoot + `/series?search={searchTerms}" type="` + mimeNavigation + `"/>
</OpenSearchDescription>`

type opdsEntry struct {
	Title   string     `xml:"title"`
	Updated time.Time  `xml:"updated"`
	Id      string     `xml:"id"`
	Content string     `xml:"content"` // Empty but tag should still exist.
	Links   []opdsLink `xml:"link"`
}

type opdsLink struct {
	Href      string `xml:"href,attr"`
	Rel       string `xml:"rel,attr"`
	Type      string `xml:"type,attr"`
	Namespace string `xml:"xmlns:pse,attr,omitempty"`
	PageCount int    `xml:"pse:count,attr,omitempty"`
}

type opdsFeed struct {
	XMLName   xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	Id        string      `xml:"id"`
	Links     []opdsLink  `xml:"link"`
	Title     string      `xml:"title"`
	Updated   time.Time   `xml:"updated"`
	Author    string      `xml:"author>name"`
	Generator string      `xml:"generator"`
	Entries   []opdsEntry `xml:"entry"`
}

func newCatalogFeed(series []Series, search string) opdsFeed {
	path := opdsRoot + "/series"
	self := path
	if strings.TrimSpace(search) == "" {
		search = ""
	} else {
		self += "?search=" + url.QueryEscape(search)
	}

	f := opdsFeed{
		Id:        "urn:pulp:catalog",
		Title:     "Catalog",
		Author:    "Pulp",
		Generator: "Pulp",
		Links: []opdsLink{
			{Href: path, Rel: "start", Type: mimeNavigation},
			{Href: self, Rel: "self", Type: mimeNavigation},
			{Href: opdsRoot + "/search", Rel: "search", Type: mimeOpenSearch},
		},
	}

	for _, s := range series {
		if s.ModTime.After(f.Updated) {
			f.Updated = s.ModTime
		}
		if search != "" && !fuzzySearch(s.Title, search) {
			continue
		}
		f.Entries = append(f.Entries, opdsEntry{
			Id:      "urn:pulp:series:" + s.Id,
			Title:   s.Title,
			Updated: s.ModTime,
			Links: []opdsLink{
				{Href: path + "/" + s.Id, Rel: "subsection", Type: mimeAcquisition},
			},
		})
	}
	return f
}

func newSeriesFeed(s Series, pubs []Publication) opdsFeed {
	path := opdsRoot + "/series"
	f := opdsFeed{
		Id:        "urn:pulp:series:" + s.Id,
		Title:     s.Title,
		Updated:   s.ModTime,
		Author:    "Pulp",
		Generator: "Pulp",
		Links: []opdsLink{
			{Href: path, Rel: "start", Type: mimeNavigation},
			{Href: path + "/" + s.Id, Rel: "self", Type: mimeAcquisition},
		},
	}

	for _, p := range pubs {
		base := opdsRoot + "/publications/" + p.Id
		label := "zip"
		if p.MimeType == mimeRar {
			label = "rar"
		}
		f.Entries = append(f.Entries, opdsEntry{
			Id:      "urn:pulp:publication:" + p.Id,
			Title:   p.Name,
			Updated: p.ModTime,
			Content: fmtArchiveSize(label, p.Size),
			Links: []opdsLink{
				{Href: base + "/thumbnail", Rel: relThumbnail, Type: mimeJpeg},
				{Href: base, Rel: relAcquisition, Type: p.MimeType},
				{
					Href:      base + "/pages/{pageNumber}",
					Rel:       relPageStream,
					Type:      p.PageMimeType,
					Namespace: "http://vaemendis.net/opds-pse/ns",
					PageCount: p.PageCount,
				},
			},
		})
	}
	return f
}

func fmtArchiveSize(label string, size int64) string {
	kib := float64(size) / 1024
	if kib < 500 {
		return fmt.Sprintf("%s - %.1f KiB", label, kib)
	}
	return fmt.Sprintf("%s - %.1f MiB", label, kib/1024)
}
