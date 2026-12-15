package web

import (
	"bytes"
	"embed"
	"html/template"
	"strings"
	"sync"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

var views = template.Must(template.New("root").Funcs(template.FuncMap{
	"firstName": func(name string) string {
		parts := strings.Fields(name)
		if len(parts) == 0 {
			return name
		}
		return parts[0]
	},
	"modelLabel": modelLabel,
	"static":     staticHref,
	"sectionArgs": func(sec sectionView, csrf string, oob bool) sectionWrap {
		return sectionWrap{Section: sec, CSRF: csrf, OOB: oob}
	},
}).ParseFS(templateFS, "templates/*.html"))

const maxPooledRenderBuf = 64 << 10

var renderBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 8192))
	},
}

func getRenderBuf() *bytes.Buffer {
	buf := renderBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	return buf
}

func putRenderBuf(buf *bytes.Buffer) {
	if buf == nil || buf.Cap() > maxPooledRenderBuf {
		return
	}
	buf.Reset()
	renderBufPool.Put(buf)
}

func execTemplate(name string, data any) (string, error) {
	buf := getRenderBuf()
	defer putRenderBuf(buf)
	if err := views.ExecuteTemplate(buf, name, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}
