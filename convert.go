package main

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html/template"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxConvertSheetRows = 50000
	maxConvertSheetCols = 200
)

type ExportPageData struct {
	Title      string
	ViewKind   string
	DocBlocks  []DocBlock
	SheetsData *SheetsViewData
	SlidesData *SlidesViewData
}

func fileConvertCategory(logicalFilename string) (category, normExt string) {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(logicalFilename)), ".")
	switch ext {
	case "docx", "odt", "rtf", "txt":
		return "doc", ext
	case "md", "markdown":
		return "doc", "md"
	case "xlsx", "ods", "csv", "tsv":
		return "sheet", ext
	case "pptx", "odp":
		return "slide", ext
	case "png", "gif":
		return "img", ext
	case "jpg", "jpeg":
		return "img", "jpg"
	default:
		return "", ""
	}
}

func conversionTargets(logicalFilename string) []string {
	cat, src := fileConvertCategory(logicalFilename)
	var all []string
	switch cat {
	case "doc":
		all = []string{"docx", "odt", "txt", "md", "html"}
	case "sheet":
		all = []string{"xlsx", "ods", "csv", "tsv", "json", "html"}
	case "slide":
		all = []string{"txt", "md", "html"}
	case "img":
		all = []string{"png", "jpg", "gif"}
	default:
		return nil
	}

	out := make([]string, 0, len(all))
	for _, t := range all {
		if t != src {
			out = append(out, t)
		}
	}
	return out
}

func matchAutoConvertRule(rule, logicalFilename string) (string, bool) {
	rule = strings.ToLower(strings.TrimSpace(rule))
	if rule == "" {
		return "", false
	}
	parts := strings.SplitN(rule, ":", 2)
	if len(parts) != 2 {
		return "", false
	}
	ruleCat, targetExt := parts[0], parts[1]
	fileCat, srcExt := fileConvertCategory(logicalFilename)
	if fileCat == "" || fileCat != ruleCat || srcExt == targetExt {
		return "", false
	}
	for _, allowed := range conversionTargets(logicalFilename) {
		if allowed == targetExt {
			return targetExt, true
		}
	}
	return "", false
}

func convertedFilename(logicalName, targetExt string) string {
	ext := filepath.Ext(logicalName)
	base := strings.TrimSuffix(logicalName, ext)
	if base == "" {
		base = logicalName
	}
	return base + "." + strings.ToLower(strings.TrimPrefix(targetExt, "."))
}

func convertFileToBytes(tmpl *template.Template, absDiskPath, logicalName, targetExt string) ([]byte, string, error) {
	target := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(targetExt), "."))
	if target == "jpeg" {
		target = "jpg"
	}

	cat, _ := fileConvertCategory(logicalName)
	if cat == "" {
		return nil, "", errors.New("этот тип файла не поддерживает автоконвертацию")
	}

	allowed := false
	for _, t := range conversionTargets(logicalName) {
		if t == target {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, "", fmt.Errorf("конвертация %s в .%s не поддерживается", logicalName, target)
	}

	var data []byte
	var err error

	switch cat {
	case "doc":
		data, err = convertDocumentFile(tmpl, absDiskPath, logicalName, target)
	case "sheet":
		data, err = convertSheetFile(tmpl, absDiskPath, logicalName, target)
	case "slide":
		data, err = convertSlideFile(tmpl, absDiskPath, logicalName, target)
	case "img":
		data, err = convertImageFile(absDiskPath, target)
	default:
		return nil, "", errors.New("неподдерживаемая категория конвертации")
	}
	if err != nil {
		return nil, "", err
	}
	return data, convertedFilename(logicalName, target), nil
}

func renderExportTemplate(tmpl *template.Template, data ExportPageData) ([]byte, error) {
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "export.html", data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func convertDocumentFile(tmpl *template.Template, absDiskPath, logicalName, target string) ([]byte, error) {
	ext := strings.ToLower(filepath.Ext(logicalName))

	var blocks []DocBlock
	var paragraphs []string

	if ext == ".txt" {
		raw, err := readFileLimited(absDiskPath, maxDocXMLBytes)
		if err != nil {
			return nil, err
		}
		text := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
		text = strings.ReplaceAll(text, "\r\n", "\n")
		text = strings.ReplaceAll(text, "\r", "\n")
		paragraphs = strings.Split(text, "\n")

		blocks = make([]DocBlock, 0, len(paragraphs))
		for _, line := range paragraphs {
			if strings.TrimSpace(line) == "" {
				blocks = append(blocks, DocBlock{Kind: "blank"})
			} else {
				blocks = append(blocks, DocBlock{
					Kind:  "p",
					Spans: []DocSpan{{Text: line}},
				})
			}
		}
	} else {
		res, err := renderDocumentPreview(absDiskPath, logicalName)
		if err != nil {
			return nil, err
		}
		blocks = res.DocBlocks
		if ext == ".md" || ext == ".markdown" {
			if raw, rErr := readFileLimited(absDiskPath, 5*1024*1024); rErr == nil {
				txt := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
				txt = strings.ReplaceAll(txt, "\r\n", "\n")
				paragraphs = strings.Split(txt, "\n")
			}
		}
		if len(paragraphs) == 0 {
			paragraphs = docBlocksToLines(blocks)
		}
	}

	switch target {
	case "txt":
		return []byte(strings.Join(docBlocksToLines(blocks), "\r\n")), nil
	case "md":
		return []byte(docBlocksToMarkdown(blocks)), nil
	case "html":
		return renderExportTemplate(tmpl, ExportPageData{
			Title:     logicalName,
			ViewKind:  "doc",
			DocBlocks: blocks,
		})
	case "docx":
		return buildDocxBytes(paragraphs)
	case "odt":
		return buildOdtBytes(paragraphs)
	default:
		return nil, errors.New("неподдерживаемый целевой формат документа")
	}
}

func convertSlideFile(tmpl *template.Template, absDiskPath, logicalName, target string) ([]byte, error) {
	res, err := renderDocumentPreview(absDiskPath, logicalName)
	if err != nil {
		return nil, err
	}
	deck := res.SlidesData

	switch target {
	case "txt":
		var lines []string
		if deck != nil {
			for idx, sl := range deck.Slides {
				if idx > 0 {
					lines = append(lines, "")
				}
				lines = append(lines, "=== "+sl.Badge+" ===")
				lines = append(lines, docBlocksToLines(sl.Blocks)...)
			}
		}
		return []byte(strings.Join(lines, "\r\n")), nil
	case "md":
		var sb strings.Builder
		if deck != nil {
			for _, sl := range deck.Slides {
				sb.WriteString("### " + sl.Badge + "\n\n")
				sb.WriteString(docBlocksToMarkdown(sl.Blocks))
				sb.WriteString("\n")
			}
		}
		return []byte(strings.TrimSpace(sb.String()) + "\n"), nil
	case "html":
		return renderExportTemplate(tmpl, ExportPageData{
			Title:      logicalName,
			ViewKind:   "slides",
			SlidesData: deck,
		})
	default:
		return nil, errors.New("неподдерживаемый целевой формат презентации")
	}
}

func convertSheetFile(tmpl *template.Template, absDiskPath, logicalName, target string) ([]byte, error) {
	sheets, err := extractSheetsFromFile(absDiskPath, logicalName, maxConvertSheetRows, maxConvertSheetCols)
	if err != nil {
		return nil, err
	}

	switch target {
	case "csv":
		return buildDelimitedBytes(sheets, ',')
	case "tsv":
		return buildDelimitedBytes(sheets, '\t')
	case "json":
		return buildSheetsJSONBytes(sheets)
	case "html":
		return renderExportTemplate(tmpl, ExportPageData{
			Title:      logicalName,
			ViewKind:   "sheets",
			SheetsData: buildSheetsViewData(sheets),
		})
	case "xlsx":
		return buildXlsxBytes(sheets)
	case "ods":
		return buildOdsBytes(sheets)
	default:
		return nil, errors.New("неподдерживаемый целевой формат таблицы")
	}
}

func convertImageFile(absDiskPath, target string) ([]byte, error) {
	f, err := os.Open(absDiskPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	img, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("не удалось декодировать изображение: %w", err)
	}

	var buf bytes.Buffer
	switch target {
	case "png":
		if err := png.Encode(&buf, img); err != nil {
			return nil, err
		}
	case "jpg":
		bounds := img.Bounds()
		rgba := image.NewRGBA(bounds)
		draw.Draw(rgba, bounds, &image.Uniform{C: color.White}, image.Point{}, draw.Src)
		draw.Draw(rgba, bounds, img, bounds.Min, draw.Over)
		if err := jpeg.Encode(&buf, rgba, &jpeg.Options{Quality: 92}); err != nil {
			return nil, err
		}
	case "gif":
		if err := gif.Encode(&buf, img, nil); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("неподдерживаемый формат изображения")
	}
	return buf.Bytes(), nil
}

func docSpansToText(spans []DocSpan) string {
	var sb strings.Builder
	for _, sp := range spans {
		switch {
		case sp.Break:
			sb.WriteByte('\n')
		case sp.Tab:
			sb.WriteByte('\t')
		case sp.PageBreak:
			sb.WriteString("\n---\n")
		case sp.Text != "":
			sb.WriteString(strings.ReplaceAll(sp.Text, "\u00a0", " "))
		}
	}
	return sb.String()
}

func docSpansToMarkdown(spans []DocSpan) string {
	var sb strings.Builder
	for _, sp := range spans {
		switch {
		case sp.Break:
			sb.WriteString("  \n")
		case sp.Tab:
			sb.WriteString("    ")
		case sp.PageBreak:
			sb.WriteString("\n---\n")
		case sp.Text != "":
			t := strings.ReplaceAll(sp.Text, "\u00a0", " ")
			if sp.Code {
				t = "`" + t + "`"
			} else {
				if sp.Strike {
					t = "~~" + t + "~~"
				}
				if sp.Italic {
					t = "*" + t + "*"
				}
				if sp.Bold {
					t = "**" + t + "**"
				}
			}
			sb.WriteString(t)
		}
	}
	return sb.String()
}

func docBlocksToLines(blocks []DocBlock) []string {
	var out []string
	for _, b := range blocks {
		switch b.Kind {
		case "blank":
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
		case "hr":
			out = append(out, "---")
		case "code":
			for _, ln := range strings.Split(strings.TrimRight(b.CodeText, "\n"), "\n") {
				out = append(out, ln)
			}
		case "ul", "ol":
			for idx, item := range b.ListItems {
				itemLines := docBlocksToLines(item)
				prefix := "- "
				if b.Kind == "ol" {
					prefix = fmt.Sprintf("%d. ", idx+1)
				}
				for li, ln := range itemLines {
					if li == 0 {
						out = append(out, prefix+ln)
					} else {
						out = append(out, "  "+ln)
					}
				}
			}
		case "table":
			for _, row := range b.TableRows {
				cells := make([]string, 0, len(row.Cells))
				for _, c := range row.Cells {
					cells = append(cells, strings.Join(docBlocksToLines(c.Blocks), " "))
				}
				out = append(out, strings.Join(cells, "\t"))
			}
		case "empty":
			continue
		default:
			txt := docSpansToText(b.Spans)
			if strings.TrimSpace(txt) != "" {
				for _, ln := range strings.Split(txt, "\n") {
					if b.Kind == "list-item" {
						out = append(out, "- "+ln)
					} else {
						out = append(out, ln)
					}
				}
			}
		}
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func docBlocksToMarkdown(blocks []DocBlock) string {
	var sb strings.Builder
	for _, b := range blocks {
		switch b.Kind {
		case "h1":
			sb.WriteString("# " + docSpansToMarkdown(b.Spans) + "\n\n")
		case "h2", "slide-title":
			sb.WriteString("## " + docSpansToMarkdown(b.Spans) + "\n\n")
		case "h3":
			sb.WriteString("### " + docSpansToMarkdown(b.Spans) + "\n\n")
		case "h4":
			sb.WriteString("#### " + docSpansToMarkdown(b.Spans) + "\n\n")
		case "h5":
			sb.WriteString("##### " + docSpansToMarkdown(b.Spans) + "\n\n")
		case "h6":
			sb.WriteString("###### " + docSpansToMarkdown(b.Spans) + "\n\n")
		case "quote":
			sb.WriteString("> " + docSpansToMarkdown(b.Spans) + "\n\n")
		case "code":
			sb.WriteString("```\n" + strings.TrimRight(b.CodeText, "\n") + "\n```\n\n")
		case "hr":
			sb.WriteString("---\n\n")
		case "list-item":
			sb.WriteString("- " + docSpansToMarkdown(b.Spans) + "\n")
		case "ul", "ol":
			for idx, item := range b.ListItems {
				prefix := "- "
				if b.Kind == "ol" {
					prefix = fmt.Sprintf("%d. ", idx+1)
				}
				txt := strings.Join(docBlocksToLines(item), " ")
				sb.WriteString(prefix + txt + "\n")
			}
			sb.WriteString("\n")
		case "table":
			for rIdx, row := range b.TableRows {
				cells := make([]string, 0, len(row.Cells))
				for _, c := range row.Cells {
					cells = append(cells, strings.Join(docBlocksToLines(c.Blocks), " "))
				}
				sb.WriteString("| " + strings.Join(cells, " | ") + " |\n")
				if rIdx == 0 {
					seps := make([]string, len(cells))
					for i := range seps {
						seps[i] = "---"
					}
					sb.WriteString("| " + strings.Join(seps, " | ") + " |\n")
				}
			}
			sb.WriteString("\n")
		case "blank", "empty", "img":
			continue
		default:
			txt := docSpansToMarkdown(b.Spans)
			if strings.TrimSpace(txt) != "" {
				sb.WriteString(txt + "\n\n")
			}
		}
	}
	res := strings.TrimSpace(sb.String())
	if res == "" {
		return ""
	}
	return res + "\n"
}

func xmlEscapeString(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func buildDocxBytes(paragraphs []string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	contentTypes := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
		`</Types>`

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>` +
		`</Relationships>`

	var doc strings.Builder
	doc.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	doc.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	if len(paragraphs) == 0 {
		doc.WriteString(`<w:p/>`)
	} else {
		for _, p := range paragraphs {
			if p == "" {
				doc.WriteString(`<w:p/>`)
			} else {
				doc.WriteString(`<w:p><w:r><w:t xml:space="preserve">` + xmlEscapeString(p) + `</w:t></w:r></w:p>`)
			}
		}
	}
	doc.WriteString(`<w:sectPr/></w:body></w:document>`)

	entries := []struct {
		name string
		body string
	}{
		{"[Content_Types].xml", contentTypes},
		{"_rels/.rels", rels},
		{"word/document.xml", doc.String()},
	}
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeZipStoredEntry(zw *zip.Writer, name, body string) error {
	hdr := &zip.FileHeader{
		Name:   name,
		Method: zip.Store,
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = w.Write([]byte(body))
	return err
}

func buildOdtBytes(paragraphs []string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	const mimeStr = "application/vnd.oasis.opendocument.text"
	if err := writeZipStoredEntry(zw, "mimetype", mimeStr); err != nil {
		return nil, err
	}

	manifest := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<manifest:manifest xmlns:manifest="urn:oasis:names:tc:opendocument:xmlns:manifest:1.0" manifest:version="1.2">` +
		`<manifest:file-entry manifest:full-path="/" manifest:media-type="` + mimeStr + `"/>` +
		`<manifest:file-entry manifest:full-path="content.xml" manifest:media-type="text/xml"/>` +
		`</manifest:manifest>`

	var content strings.Builder
	content.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	content.WriteString(`<office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" office:version="1.2"><office:body><office:text>`)
	if len(paragraphs) == 0 {
		content.WriteString(`<text:p/>`)
	} else {
		for _, p := range paragraphs {
			content.WriteString(`<text:p>` + xmlEscapeString(p) + `</text:p>`)
		}
	}
	content.WriteString(`</office:text></office:body></office:document-content>`)

	for _, item := range []struct{ name, body string }{
		{"META-INF/manifest.xml", manifest},
		{"content.xml", content.String()},
	} {
		w, err := zw.Create(item.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(item.body)); err != nil {
			return nil, err
		}
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildDelimitedBytes(sheets []parsedSheet, comma rune) ([]byte, error) {
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	w := csv.NewWriter(&buf)
	w.Comma = comma

	if len(sheets) > 0 {
		for _, row := range sheets[0].Rows {
			if err := w.Write(row); err != nil {
				return nil, err
			}
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildSheetsJSONBytes(sheets []parsedSheet) ([]byte, error) {
	sheetToData := func(sh parsedSheet) any {
		if len(sh.Rows) >= 2 {
			headers := sh.Rows[0]
			useHeaders := true
			seen := make(map[string]bool)
			for _, h := range headers {
				trim := strings.TrimSpace(h)
				if trim == "" || seen[trim] {
					useHeaders = false
					break
				}
				seen[trim] = true
			}
			if useHeaders {
				records := make([]map[string]string, 0, len(sh.Rows)-1)
				for _, row := range sh.Rows[1:] {
					obj := make(map[string]string, len(headers))
					for i, h := range headers {
						val := ""
						if i < len(row) {
							val = row[i]
						}
						obj[strings.TrimSpace(h)] = val
					}
					records = append(records, obj)
				}
				return records
			}
		}
		return sh.Rows
	}

	if len(sheets) == 1 {
		return json.MarshalIndent(sheetToData(sheets[0]), "", "  ")
	}
	out := make(map[string]any, len(sheets))
	for _, sh := range sheets {
		out[sh.Name] = sheetToData(sh)
	}
	return json.MarshalIndent(out, "", "  ")
}

func sanitizeSheetTitle(name string, fallbackIdx int) string {
	var sb strings.Builder
	for _, r := range name {
		if strings.ContainsRune(`\/?*[]':`, r) || r < 0x20 {
			continue
		}
		sb.WriteRune(r)
	}
	clean := strings.TrimSpace(sb.String())
	if clean == "" {
		clean = fmt.Sprintf("Sheet%d", fallbackIdx)
	}
	runes := []rune(clean)
	if len(runes) > 31 {
		clean = string(runes[:31])
	}
	return clean
}

func isExcelNumber(s string) bool {
	if s == "" || len(s) > 15 {
		return false
	}
	i := 0
	if s[0] == '-' {
		if len(s) == 1 {
			return false
		}
		i = 1
	}
	if s[i] == '0' && i+1 < len(s) && s[i+1] != '.' {
		return false
	}
	digits := 0
	dots := 0
	for ; i < len(s); i++ {
		ch := s[i]
		if ch >= '0' && ch <= '9' {
			digits++
		} else if ch == '.' && dots == 0 {
			dots++
		} else {
			return false
		}
	}
	return digits > 0
}

func buildXlsxBytes(sheets []parsedSheet) ([]byte, error) {
	if len(sheets) == 0 {
		sheets = []parsedSheet{{Name: "Sheet1"}}
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	var ct strings.Builder
	ct.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	ct.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	ct.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	ct.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	ct.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	for idx := range sheets {
		ct.WriteString(fmt.Sprintf(`<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, idx+1))
	}
	ct.WriteString(`</Types>`)

	rootRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`</Relationships>`

	var wb strings.Builder
	wb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	wb.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>`)

	var wbRels strings.Builder
	wbRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	wbRels.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)

	for idx, sh := range sheets {
		sheetNum := idx + 1
		sName := sanitizeSheetTitle(sh.Name, sheetNum)
		wb.WriteString(fmt.Sprintf(`<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, xmlEscapeString(sName), sheetNum, sheetNum))
		wbRels.WriteString(fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, sheetNum, sheetNum))
	}
	wb.WriteString(`</sheets></workbook>`)
	wbRels.WriteString(`</Relationships>`)

	staticFiles := []struct{ name, body string }{
		{"[Content_Types].xml", ct.String()},
		{"_rels/.rels", rootRels},
		{"xl/workbook.xml", wb.String()},
		{"xl/_rels/workbook.xml.rels", wbRels.String()},
	}
	for _, sf := range staticFiles {
		w, err := zw.Create(sf.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(sf.body)); err != nil {
			return nil, err
		}
	}

	for idx, sh := range sheets {
		var ws strings.Builder
		ws.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
		ws.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
		for rIdx, row := range sh.Rows {
			ws.WriteString(fmt.Sprintf(`<row r="%d">`, rIdx+1))
			for cIdx, val := range row {
				if val == "" {
					continue
				}
				ref := fmt.Sprintf("%s%d", indexToColLetters(cIdx), rIdx+1)
				if isExcelNumber(val) {
					ws.WriteString(fmt.Sprintf(`<c r="%s"><v>%s</v></c>`, ref, xmlEscapeString(val)))
				} else {
					ws.WriteString(fmt.Sprintf(`<c r="%s" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, ref, xmlEscapeString(val)))
				}
			}
			ws.WriteString(`</row>`)
		}
		ws.WriteString(`</sheetData></worksheet>`)

		w, err := zw.Create(fmt.Sprintf("xl/worksheets/sheet%d.xml", idx+1))
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(ws.String())); err != nil {
			return nil, err
		}
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildOdsBytes(sheets []parsedSheet) ([]byte, error) {
	if len(sheets) == 0 {
		sheets = []parsedSheet{{Name: "Sheet1"}}
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	const mimeStr = "application/vnd.oasis.opendocument.spreadsheet"
	if err := writeZipStoredEntry(zw, "mimetype", mimeStr); err != nil {
		return nil, err
	}

	manifest := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<manifest:manifest xmlns:manifest="urn:oasis:names:tc:opendocument:xmlns:manifest:1.0" manifest:version="1.2">` +
		`<manifest:file-entry manifest:full-path="/" manifest:media-type="` + mimeStr + `"/>` +
		`<manifest:file-entry manifest:full-path="content.xml" manifest:media-type="text/xml"/>` +
		`</manifest:manifest>`

	var content strings.Builder
	content.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	content.WriteString(`<office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" office:version="1.2"><office:body><office:spreadsheet>`)

	for idx, sh := range sheets {
		sName := sanitizeSheetTitle(sh.Name, idx+1)
		content.WriteString(`<table:table table:name="` + xmlEscapeString(sName) + `">`)
		for _, row := range sh.Rows {
			content.WriteString(`<table:table-row>`)
			for _, val := range row {
				if val == "" {
					content.WriteString(`<table:table-cell/>`)
				} else {
					content.WriteString(`<table:table-cell office:value-type="string"><text:p>` + xmlEscapeString(val) + `</text:p></table:table-cell>`)
				}
			}
			content.WriteString(`</table:table-row>`)
		}
		content.WriteString(`</table:table>`)
	}
	content.WriteString(`</office:spreadsheet></office:body></office:document-content>`)

	for _, item := range []struct{ name, body string }{
		{"META-INF/manifest.xml", manifest},
		{"content.xml", content.String()},
	} {
		w, err := zw.Create(item.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(item.body)); err != nil {
			return nil, err
		}
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
