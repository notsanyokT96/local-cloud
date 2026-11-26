package main

import (
	"archive/zip"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"html/template"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	maxDocXMLBytes   = 25 * 1024 * 1024
	maxSingleImgSize = 2 * 1024 * 1024
	maxTotalImgSize  = 10 * 1024 * 1024
)

type DocSpan struct {
	Text      string
	Bold      bool
	Italic    bool
	Underline bool
	Strike    bool
	Code      bool
	Link      bool
	Break     bool
	Tab       bool
	PageBreak bool
	ImageSrc  template.URL
}

type DocCell struct {
	ColSpan int
	RowSpan int
	IsHead  bool
	Blocks  []DocBlock
}

type DocRow struct {
	Cells []DocCell
}

type DocBlock struct {
	Kind      string
	Align     string
	Spans     []DocSpan
	CodeText  string
	ImageSrc  template.URL
	ListItems [][]DocBlock
	TableRows []DocRow
	EmptyText string
}

type previewResult struct {
	ViewKind   string
	Format     string
	IsWide     bool
	IsCode     bool
	MetaExtra  string
	DocBlocks  []DocBlock
	SheetsData *SheetsViewData
	SlidesData *SlidesViewData
	CodeData   *CodeViewData
	TextData   *TextViewData
}

var safePreviewImageMimes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
}

func isPreviewableDoc(logicalFilename string) bool {
	if isCodePreviewFile(logicalFilename) || isEditableTextFile(logicalFilename) {
		return true
	}
	switch strings.ToLower(filepath.Ext(logicalFilename)) {
	case ".docx", ".odt", ".rtf", ".md", ".markdown",
		".xlsx", ".ods", ".csv", ".tsv",
		".pptx", ".odp":
		return true
	default:
		return false
	}
}

func renderDocumentPreview(absDiskPath, logicalFilename string) (previewResult, error) {
	if isCodePreviewFile(logicalFilename) {
		return parseCodePreview(absDiskPath, logicalFilename)
	}
	ext := strings.ToLower(filepath.Ext(logicalFilename))
	switch ext {
	case ".docx":
		blocks, err := parseDocxBlocks(absDiskPath)
		return previewResult{ViewKind: "doc", Format: "DOCX", DocBlocks: blocks}, err
	case ".odt":
		blocks, err := parseOdtBlocks(absDiskPath)
		return previewResult{ViewKind: "doc", Format: "ODT", DocBlocks: blocks}, err
	case ".rtf":
		blocks, err := parseRtfBlocks(absDiskPath)
		return previewResult{ViewKind: "doc", Format: "RTF", DocBlocks: blocks}, err
	case ".md", ".markdown":
		blocks, err := parseMarkdownBlocks(absDiskPath)
		return previewResult{ViewKind: "doc", Format: "MARKDOWN", DocBlocks: blocks}, err
	case ".xlsx":
		data, err := parseXlsxView(absDiskPath)
		return previewResult{ViewKind: "sheets", Format: "XLSX", IsWide: true, SheetsData: data}, err
	case ".ods":
		data, err := parseOdsView(absDiskPath)
		return previewResult{ViewKind: "sheets", Format: "ODS", IsWide: true, SheetsData: data}, err
	case ".csv":
		data, err := parseDelimitedView(absDiskPath, 0)
		return previewResult{ViewKind: "sheets", Format: "CSV", IsWide: true, SheetsData: data}, err
	case ".tsv":
		data, err := parseDelimitedView(absDiskPath, '\t')
		return previewResult{ViewKind: "sheets", Format: "TSV", IsWide: true, SheetsData: data}, err
	case ".pptx":
		data, err := parsePptxView(absDiskPath)
		return previewResult{ViewKind: "slides", Format: "PPTX", IsWide: true, SlidesData: data}, err
	case ".odp":
		data, err := parseOdpView(absDiskPath)
		return previewResult{ViewKind: "slides", Format: "ODP", IsWide: true, SlidesData: data}, err
	default:
		if isEditableTextFile(logicalFilename) {
			return parsePlainTextPreview(absDiskPath, logicalFilename)
		}
		return previewResult{}, errors.New("формат не поддерживается встроенным просмотрщиком")
	}
}

func spansHaveContent(spans []DocSpan) bool {
	for _, s := range spans {
		if s.ImageSrc != "" || s.PageBreak || strings.TrimSpace(s.Text) != "" {
			return true
		}
	}
	return false
}

func readFileLimited(absPath string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("файл слишком большой для встроенного предпросмотра")
	}
	return data, nil
}

func readZipFileLimited(zr *zip.ReadCloser, target string, maxBytes int64) ([]byte, error) {
	cleanTarget := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(target, "\\", "/")), "/")
	for _, f := range zr.File {
		name := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(f.Name, "\\", "/")), "/")
		if strings.EqualFold(name, cleanTarget) {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			lr := io.LimitReader(rc, maxBytes+1)
			data, err := io.ReadAll(lr)
			if err != nil {
				return nil, err
			}
			if int64(len(data)) > maxBytes {
				return nil, errors.New("документ слишком большой для встроенного предпросмотра")
			}
			return data, nil
		}
	}
	return nil, fmt.Errorf("файл %s не найден внутри архива", cleanTarget)
}

type imgBudget struct {
	used int64
}

func (b *imgBudget) loadDataURI(zr *zip.ReadCloser, zipEntryPath string) template.URL {
	if b.used >= maxTotalImgSize {
		return ""
	}
	ext := strings.ToLower(path.Ext(zipEntryPath))
	mimeType, ok := safePreviewImageMimes[ext]
	if !ok {
		return ""
	}
	data, err := readZipFileLimited(zr, zipEntryPath, maxSingleImgSize)
	if err != nil || len(data) == 0 {
		return ""
	}
	if b.used+int64(len(data)) > maxTotalImgSize {
		return ""
	}
	b.used += int64(len(data))
	return template.URL("data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data))
}

func getAttr(attrs []xml.Attr, localName string) (string, bool) {
	for _, a := range attrs {
		if a.Name.Local == localName {
			return a.Value, true
		}
	}
	return "", false
}

type ooxmlRelationships struct {
	Items []struct {
		ID         string `xml:"Id,attr"`
		Type       string `xml:"Type,attr"`
		Target     string `xml:"Target,attr"`
		TargetMode string `xml:"TargetMode,attr"`
	} `xml:"Relationship"`
}

func resolveZipRelTarget(baseDir, target string) string {
	t := strings.ReplaceAll(target, "\\", "/")
	if strings.HasPrefix(t, "/") {
		return strings.TrimPrefix(path.Clean(t), "/")
	}
	return strings.TrimPrefix(path.Clean("/"+baseDir+"/"+t), "/")
}

func parseZipRelationships(zr *zip.ReadCloser, relsPath, baseDir string) map[string]string {
	rels := make(map[string]string)
	data, err := readZipFileLimited(zr, relsPath, 2*1024*1024)
	if err != nil {
		return rels
	}
	var parsed ooxmlRelationships
	if err := xml.Unmarshal(data, &parsed); err != nil {
		return rels
	}
	for _, item := range parsed.Items {
		if item.ID != "" && item.Target != "" && !strings.EqualFold(item.TargetMode, "External") {
			rels[item.ID] = resolveZipRelTarget(baseDir, item.Target)
		}
	}
	return rels
}

type docxParser struct {
	zr     *zip.ReadCloser
	rels   map[string]string
	budget *imgBudget
}

func parseDocxBlocks(absPath string) ([]DocBlock, error) {
	zr, err := zip.OpenReader(absPath)
	if err != nil {
		return nil, errors.New("не удалось открыть .docx как ZIP-архив (возможно, файл зашифрован или повреждён)")
	}
	defer zr.Close()

	docXML, err := readZipFileLimited(zr, "word/document.xml", maxDocXMLBytes)
	if err != nil {
		return nil, errors.New("внутри .docx не найден word/document.xml")
	}

	p := &docxParser{
		zr:     zr,
		rels:   parseZipRelationships(zr, "word/_rels/document.xml.rels", "word"),
		budget: &imgBudget{},
	}

	dec := xml.NewDecoder(strings.NewReader(string(docXML)))
	var blocks []DocBlock

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("ошибка разбора XML: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if ok && se.Name.Local == "body" {
			if err := p.parseBlockContainer(dec, &blocks, "body"); err != nil {
				return nil, err
			}
			break
		}
	}

	if len(blocks) == 0 {
		return []DocBlock{{Kind: "empty", EmptyText: "Документ пустой или не содержит отображаемого текста."}}, nil
	}
	return blocks, nil
}

func (p *docxParser) parseBlockContainer(dec *xml.Decoder, out *[]DocBlock, endTag string) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				blk, err := p.parseParagraph(dec)
				if err != nil {
					return err
				}
				*out = append(*out, blk)
			case "tbl":
				blk, err := p.parseTable(dec)
				if err != nil {
					return err
				}
				*out = append(*out, blk)
			case "sdt", "sdtContent":
				if err := p.parseBlockContainer(dec, out, t.Name.Local); err != nil {
					return err
				}
			default:
				if err := dec.Skip(); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == endTag {
				return nil
			}
		}
	}
}

func (p *docxParser) parseParagraph(dec *xml.Decoder) (DocBlock, error) {
	var style string
	var align string
	isList := false
	var spans []DocSpan

	for {
		tok, err := dec.Token()
		if err != nil {
			return DocBlock{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "pPr":
				s, a, list, err := p.parseParagraphProps(dec)
				if err != nil {
					return DocBlock{}, err
				}
				style, align, isList = s, a, list
			case "r":
				if err := p.parseRun(dec, &spans); err != nil {
					return DocBlock{}, err
				}
			case "hyperlink", "ins", "smartTag", "sdt", "sdtContent":
				if err := p.parseInlineContainer(dec, &spans, t.Name.Local); err != nil {
					return DocBlock{}, err
				}
			default:
				if err := dec.Skip(); err != nil {
					return DocBlock{}, err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "p" {
				if !spansHaveContent(spans) {
					return DocBlock{Kind: "blank"}, nil
				}
				kind := mapDocxParagraphStyle(style, isList)
				return DocBlock{
					Kind:  kind,
					Align: align,
					Spans: spans,
				}, nil
			}
		}
	}
}

func (p *docxParser) parseParagraphProps(dec *xml.Decoder) (style, align string, isList bool, err error) {
	for {
		tok, e := dec.Token()
		if e != nil {
			return "", "", false, e
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "pStyle":
				if v, ok := getAttr(t.Attr, "val"); ok {
					style = v
				}
				if e := dec.Skip(); e != nil {
					return "", "", false, e
				}
			case "numPr":
				isList = true
				if e := dec.Skip(); e != nil {
					return "", "", false, e
				}
			case "jc":
				if v, ok := getAttr(t.Attr, "val"); ok {
					switch strings.ToLower(v) {
					case "center":
						align = "center"
					case "right", "end":
						align = "right"
					case "both", "distribute":
						align = "justify"
					}
				}
				if e := dec.Skip(); e != nil {
					return "", "", false, e
				}
			default:
				if e := dec.Skip(); e != nil {
					return "", "", false, e
				}
			}
		case xml.EndElement:
			if t.Name.Local == "pPr" {
				return style, align, isList, nil
			}
		}
	}
}

func (p *docxParser) parseInlineContainer(dec *xml.Decoder, spans *[]DocSpan, endTag string) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "r":
				if err := p.parseRun(dec, spans); err != nil {
					return err
				}
			case "hyperlink", "ins", "smartTag", "sdt", "sdtContent":
				if err := p.parseInlineContainer(dec, spans, t.Name.Local); err != nil {
					return err
				}
			default:
				if err := dec.Skip(); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == endTag {
				return nil
			}
		}
	}
}

func (p *docxParser) parseRun(dec *xml.Decoder, spans *[]DocSpan) error {
	var bold, italic, underline, strike bool
	var runSpans []DocSpan

	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "rPr":
				b, i, u, s, err := p.parseRunProps(dec)
				if err != nil {
					return err
				}
				bold, italic, underline, strike = b, i, u, s
			case "t":
				txt, err := readElementText(dec, "t")
				if err != nil {
					return err
				}
				if txt != "" {
					runSpans = append(runSpans, DocSpan{Text: txt})
				}
			case "tab":
				runSpans = append(runSpans, DocSpan{Tab: true})
				if err := dec.Skip(); err != nil {
					return err
				}
			case "br":
				if brType, ok := getAttr(t.Attr, "type"); ok && strings.EqualFold(brType, "page") {
					runSpans = append(runSpans, DocSpan{PageBreak: true})
				} else {
					runSpans = append(runSpans, DocSpan{Break: true})
				}
				if err := dec.Skip(); err != nil {
					return err
				}
			case "cr":
				runSpans = append(runSpans, DocSpan{Break: true})
				if err := dec.Skip(); err != nil {
					return err
				}
			case "drawing", "pict":
				uris, err := p.parseDrawing(dec, t.Name.Local)
				if err != nil {
					return err
				}
				for _, uri := range uris {
					runSpans = append(runSpans, DocSpan{ImageSrc: uri})
				}
			default:
				if err := dec.Skip(); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "r" {
				for idx := range runSpans {
					if runSpans[idx].Text != "" {
						runSpans[idx].Bold = bold
						runSpans[idx].Italic = italic
						runSpans[idx].Underline = underline
						runSpans[idx].Strike = strike
					}
				}
				*spans = append(*spans, runSpans...)
				return nil
			}
		}
	}
}

func (p *docxParser) parseRunProps(dec *xml.Decoder) (bold, italic, underline, strike bool, err error) {
	for {
		tok, e := dec.Token()
		if e != nil {
			return false, false, false, false, e
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "b":
				bold = isOOXMLFlagTrue(t.Attr)
			case "i":
				italic = isOOXMLFlagTrue(t.Attr)
			case "u":
				if v, ok := getAttr(t.Attr, "val"); !ok || !strings.EqualFold(v, "none") {
					underline = true
				}
			case "strike", "dstrike":
				strike = isOOXMLFlagTrue(t.Attr)
			}
			if e := dec.Skip(); e != nil {
				return false, false, false, false, e
			}
		case xml.EndElement:
			if t.Name.Local == "rPr" {
				return bold, italic, underline, strike, nil
			}
		}
	}
}

func isOOXMLFlagTrue(attrs []xml.Attr) bool {
	if v, ok := getAttr(attrs, "val"); ok {
		lv := strings.ToLower(strings.TrimSpace(v))
		if lv == "0" || lv == "false" || lv == "off" || lv == "none" {
			return false
		}
	}
	return true
}

func (p *docxParser) parseDrawing(dec *xml.Decoder, endTag string) ([]template.URL, error) {
	var uris []template.URL
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "blip" {
				if rID, ok := getAttr(t.Attr, "embed"); ok {
					if target, exists := p.rels[rID]; exists {
						if uri := p.budget.loadDataURI(p.zr, target); uri != "" {
							uris = append(uris, uri)
						}
					}
				}
			} else if t.Name.Local == "imagedata" {
				if rID, ok := getAttr(t.Attr, "id"); ok {
					if target, exists := p.rels[rID]; exists {
						if uri := p.budget.loadDataURI(p.zr, target); uri != "" {
							uris = append(uris, uri)
						}
					}
				}
			}
		case xml.EndElement:
			if t.Name.Local == endTag {
				return uris, nil
			}
		}
	}
}

func (p *docxParser) parseTable(dec *xml.Decoder) (DocBlock, error) {
	var rows []DocRow
	for {
		tok, err := dec.Token()
		if err != nil {
			return DocBlock{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "tr" {
				row, err := p.parseTableRow(dec)
				if err != nil {
					return DocBlock{}, err
				}
				rows = append(rows, row)
			} else {
				if err := dec.Skip(); err != nil {
					return DocBlock{}, err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "tbl" {
				return DocBlock{Kind: "table", TableRows: rows}, nil
			}
		}
	}
}

func (p *docxParser) parseTableRow(dec *xml.Decoder) (DocRow, error) {
	var cells []DocCell
	for {
		tok, err := dec.Token()
		if err != nil {
			return DocRow{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "tc" {
				cell, err := p.parseTableCell(dec)
				if err != nil {
					return DocRow{}, err
				}
				cells = append(cells, cell)
			} else {
				if err := dec.Skip(); err != nil {
					return DocRow{}, err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "tr" {
				return DocRow{Cells: cells}, nil
			}
		}
	}
}

func (p *docxParser) parseTableCell(dec *xml.Decoder) (DocCell, error) {
	colspan := 1
	var blocks []DocBlock

	for {
		tok, err := dec.Token()
		if err != nil {
			return DocCell{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tcPr":
				span, err := parseDocxCellProps(dec)
				if err != nil {
					return DocCell{}, err
				}
				if span > 1 {
					colspan = span
				}
			case "p":
				blk, err := p.parseParagraph(dec)
				if err != nil {
					return DocCell{}, err
				}
				blocks = append(blocks, blk)
			case "tbl":
				blk, err := p.parseTable(dec)
				if err != nil {
					return DocCell{}, err
				}
				blocks = append(blocks, blk)
			default:
				if err := dec.Skip(); err != nil {
					return DocCell{}, err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "tc" {
				return DocCell{ColSpan: colspan, RowSpan: 1, Blocks: blocks}, nil
			}
		}
	}
}

func parseDocxCellProps(dec *xml.Decoder) (int, error) {
	span := 1
	for {
		tok, err := dec.Token()
		if err != nil {
			return 1, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "gridSpan" {
				if v, ok := getAttr(t.Attr, "val"); ok {
					if n, err := strconv.Atoi(v); err == nil && n > 1 && n <= 32 {
						span = n
					}
				}
			}
			if err := dec.Skip(); err != nil {
				return 1, err
			}
		case xml.EndElement:
			if t.Name.Local == "tcPr" {
				return span, nil
			}
		}
	}
}

func mapDocxParagraphStyle(style string, isList bool) string {
	s := strings.ToLower(strings.TrimSpace(style))
	switch {
	case s == "title" || s == "heading1" || s == "heading 1" || s == "1" || s == "заголовок1" || s == "заголовок 1":
		return "h1"
	case s == "subtitle" || s == "heading2" || s == "heading 2" || s == "2" || s == "заголовок2" || s == "заголовок 2":
		return "h2"
	case s == "heading3" || s == "heading 3" || s == "3" || s == "заголовок3" || s == "заголовок 3":
		return "h3"
	case s == "heading4" || s == "heading 4" || s == "4" || s == "заголовок4" || s == "заголовок 4":
		return "h4"
	case isList || strings.Contains(s, "list"):
		return "list-item"
	default:
		return "p"
	}
}

func readElementText(dec *xml.Decoder, endTag string) (string, error) {
	var sb strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.CharData:
			sb.Write(t)
		case xml.StartElement:
			if err := dec.Skip(); err != nil {
				return "", err
			}
		case xml.EndElement:
			if t.Name.Local == endTag {
				return sb.String(), nil
			}
		}
	}
}

type odtStyle struct {
	Bold      bool
	Italic    bool
	Underline bool
	Strike    bool
	Align     string
}

type odtParser struct {
	zr     *zip.ReadCloser
	styles map[string]odtStyle
	budget *imgBudget
}

func parseOdtBlocks(absPath string) ([]DocBlock, error) {
	zr, err := zip.OpenReader(absPath)
	if err != nil {
		return nil, errors.New("не удалось открыть .odt как ZIP-архив (возможно, файл зашифрован или повреждён)")
	}
	defer zr.Close()

	contentXML, err := readZipFileLimited(zr, "content.xml", maxDocXMLBytes)
	if err != nil {
		return nil, errors.New("внутри .odt не найден content.xml")
	}

	p := &odtParser{
		zr:     zr,
		styles: make(map[string]odtStyle),
		budget: &imgBudget{},
	}

	dec := xml.NewDecoder(strings.NewReader(string(contentXML)))
	var blocks []DocBlock

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("ошибка разбора ODT XML: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "automatic-styles":
			if err := p.parseAutomaticStyles(dec); err != nil {
				return nil, err
			}
		case "text":
			if err := p.parseBlocks(dec, &blocks, "text"); err != nil {
				return nil, err
			}
		}
	}

	if len(blocks) == 0 {
		return []DocBlock{{Kind: "empty", EmptyText: "Документ пустой или не содержит отображаемого текста."}}, nil
	}
	return blocks, nil
}

func (p *odtParser) parseAutomaticStyles(dec *xml.Decoder) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "style" {
				name, _ := getAttr(t.Attr, "name")
				st, err := parseOdtStyleDef(dec)
				if err != nil {
					return err
				}
				if name != "" {
					p.styles[name] = st
				}
			} else {
				if err := dec.Skip(); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "automatic-styles" {
				return nil
			}
		}
	}
}

func parseOdtStyleDef(dec *xml.Decoder) (odtStyle, error) {
	var st odtStyle
	for {
		tok, err := dec.Token()
		if err != nil {
			return st, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "text-properties":
				if fw, ok := getAttr(t.Attr, "font-weight"); ok {
					lfw := strings.ToLower(fw)
					if lfw == "bold" || lfw == "700" || lfw == "800" || lfw == "900" {
						st.Bold = true
					}
				}
				if fs, ok := getAttr(t.Attr, "font-style"); ok && strings.EqualFold(fs, "italic") {
					st.Italic = true
				}
				if ul, ok := getAttr(t.Attr, "text-underline-style"); ok && ul != "" && !strings.EqualFold(ul, "none") {
					st.Underline = true
				}
				if lt, ok := getAttr(t.Attr, "text-line-through-style"); ok && lt != "" && !strings.EqualFold(lt, "none") {
					st.Strike = true
				}
			case "paragraph-properties":
				if al, ok := getAttr(t.Attr, "text-align"); ok {
					switch strings.ToLower(al) {
					case "center":
						st.Align = "center"
					case "end", "right":
						st.Align = "right"
					case "justify":
						st.Align = "justify"
					}
				}
			}
			if err := dec.Skip(); err != nil {
				return st, err
			}
		case xml.EndElement:
			if t.Name.Local == "style" {
				return st, nil
			}
		}
	}
}

func (p *odtParser) parseBlocks(dec *xml.Decoder, out *[]DocBlock, endTag string) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "h":
				level := 2
				if lv, ok := getAttr(t.Attr, "outline-level"); ok {
					if n, err := strconv.Atoi(lv); err == nil && n >= 1 && n <= 6 {
						level = n
					}
				}
				styleName, _ := getAttr(t.Attr, "style-name")
				blk, ok, err := p.parseTextBlock(dec, fmt.Sprintf("h%d", level), "h", styleName)
				if err != nil {
					return err
				}
				if ok {
					*out = append(*out, blk)
				}
			case "p":
				styleName, _ := getAttr(t.Attr, "style-name")
				blk, ok, err := p.parseTextBlock(dec, "p", "p", styleName)
				if err != nil {
					return err
				}
				if ok {
					*out = append(*out, blk)
				}
			case "list":
				blk, err := p.parseList(dec)
				if err != nil {
					return err
				}
				*out = append(*out, blk)
			case "table":
				blk, err := p.parseTable(dec)
				if err != nil {
					return err
				}
				*out = append(*out, blk)
			case "section":
				if err := p.parseBlocks(dec, out, "section"); err != nil {
					return err
				}
			default:
				if err := dec.Skip(); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == endTag {
				return nil
			}
		}
	}
}

func mergeOdtStyle(base, extra odtStyle) odtStyle {
	return odtStyle{
		Bold:      base.Bold || extra.Bold,
		Italic:    base.Italic || extra.Italic,
		Underline: base.Underline || extra.Underline,
		Strike:    base.Strike || extra.Strike,
		Align:     base.Align,
	}
}

func (p *odtParser) parseTextBlock(dec *xml.Decoder, kind, endTag, styleName string) (DocBlock, bool, error) {
	st := p.styles[styleName]
	var spans []DocSpan
	if err := p.parseInline(dec, &spans, endTag, st, false); err != nil {
		return DocBlock{}, false, err
	}

	if !spansHaveContent(spans) {
		if kind == "p" {
			return DocBlock{Kind: "blank"}, true, nil
		}
		return DocBlock{}, false, nil
	}

	return DocBlock{
		Kind:  kind,
		Align: st.Align,
		Spans: spans,
	}, true, nil
}

func (p *odtParser) parseInline(dec *xml.Decoder, spans *[]DocSpan, endTag string, st odtStyle, isLink bool) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.CharData:
			if len(t) > 0 {
				*spans = append(*spans, DocSpan{
					Text:      string(t),
					Bold:      st.Bold,
					Italic:    st.Italic,
					Underline: st.Underline,
					Strike:    st.Strike,
					Link:      isLink,
				})
			}
		case xml.StartElement:
			switch t.Name.Local {
			case "span":
				styleName, _ := getAttr(t.Attr, "style-name")
				merged := mergeOdtStyle(st, p.styles[styleName])
				if err := p.parseInline(dec, spans, "span", merged, isLink); err != nil {
					return err
				}
			case "a":
				if err := p.parseInline(dec, spans, "a", st, true); err != nil {
					return err
				}
			case "s":
				count := 1
				if c, ok := getAttr(t.Attr, "c"); ok {
					if n, err := strconv.Atoi(c); err == nil && n > 0 {
						if n > 64 {
							n = 64
						}
						count = n
					}
				}
				*spans = append(*spans, DocSpan{
					Text:      strings.Repeat("\u00a0", count),
					Bold:      st.Bold,
					Italic:    st.Italic,
					Underline: st.Underline,
					Strike:    st.Strike,
					Link:      isLink,
				})
				if err := dec.Skip(); err != nil {
					return err
				}
			case "tab":
				*spans = append(*spans, DocSpan{Tab: true})
				if err := dec.Skip(); err != nil {
					return err
				}
			case "line-break":
				*spans = append(*spans, DocSpan{Break: true})
				if err := dec.Skip(); err != nil {
					return err
				}
			case "frame":
				if err := p.parseFrame(dec, spans); err != nil {
					return err
				}
			default:
				if err := dec.Skip(); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == endTag {
				return nil
			}
		}
	}
}

func (p *odtParser) parseFrame(dec *xml.Decoder, spans *[]DocSpan) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "image" {
				if href, ok := getAttr(t.Attr, "href"); ok && href != "" {
					if uri := p.budget.loadDataURI(p.zr, href); uri != "" {
						*spans = append(*spans, DocSpan{ImageSrc: uri})
					}
				}
			}
			if err := dec.Skip(); err != nil {
				return err
			}
		case xml.EndElement:
			if t.Name.Local == "frame" {
				return nil
			}
		}
	}
}

func (p *odtParser) parseList(dec *xml.Decoder) (DocBlock, error) {
	var items [][]DocBlock
	for {
		tok, err := dec.Token()
		if err != nil {
			return DocBlock{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "list-item" {
				var itemBlocks []DocBlock
				if err := p.parseBlocks(dec, &itemBlocks, "list-item"); err != nil {
					return DocBlock{}, err
				}
				items = append(items, itemBlocks)
			} else {
				if err := dec.Skip(); err != nil {
					return DocBlock{}, err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "list" {
				return DocBlock{Kind: "ul", ListItems: items}, nil
			}
		}
	}
}

func (p *odtParser) parseTable(dec *xml.Decoder) (DocBlock, error) {
	var rows []DocRow
	for {
		tok, err := dec.Token()
		if err != nil {
			return DocBlock{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "table-row":
				row, err := p.parseTableRow(dec)
				if err != nil {
					return DocBlock{}, err
				}
				rows = append(rows, row)
			case "table-header-rows":
				if err := p.parseTableRowGroup(dec, &rows, "table-header-rows"); err != nil {
					return DocBlock{}, err
				}
			default:
				if err := dec.Skip(); err != nil {
					return DocBlock{}, err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "table" {
				return DocBlock{Kind: "table", TableRows: rows}, nil
			}
		}
	}
}

func (p *odtParser) parseTableRowGroup(dec *xml.Decoder, rows *[]DocRow, endTag string) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "table-row" {
				row, err := p.parseTableRow(dec)
				if err != nil {
					return err
				}
				*rows = append(*rows, row)
			} else {
				if err := dec.Skip(); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == endTag {
				return nil
			}
		}
	}
}

func (p *odtParser) parseTableRow(dec *xml.Decoder) (DocRow, error) {
	var cells []DocCell
	for {
		tok, err := dec.Token()
		if err != nil {
			return DocRow{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "table-cell" {
				colspan := 1
				rowspan := 1
				if cs, ok := getAttr(t.Attr, "number-columns-spanned"); ok {
					if n, err := strconv.Atoi(cs); err == nil && n > 1 && n <= 32 {
						colspan = n
					}
				}
				if rs, ok := getAttr(t.Attr, "number-rows-spanned"); ok {
					if n, err := strconv.Atoi(rs); err == nil && n > 1 && n <= 64 {
						rowspan = n
					}
				}
				var cellBlocks []DocBlock
				if err := p.parseBlocks(dec, &cellBlocks, "table-cell"); err != nil {
					return DocRow{}, err
				}
				cells = append(cells, DocCell{
					ColSpan: colspan,
					RowSpan: rowspan,
					Blocks:  cellBlocks,
				})
			} else {
				if err := dec.Skip(); err != nil {
					return DocRow{}, err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "table-row" {
				return DocRow{Cells: cells}, nil
			}
		}
	}
}

var cp1251Table = [128]rune{
	0x0402, 0x0403, 0x201A, 0x0453, 0x201E, 0x2026, 0x2020, 0x2021,
	0x20AC, 0x2030, 0x0409, 0x2039, 0x040A, 0x040C, 0x040B, 0x040F,
	0x0452, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0xFFFD, 0x2122, 0x0459, 0x203A, 0x045A, 0x045C, 0x045B, 0x045F,
	0x00A0, 0x040E, 0x045E, 0x0408, 0x00A4, 0x0490, 0x00A6, 0x00A7,
	0x0401, 0x00A9, 0x0404, 0x00AB, 0x00AC, 0x00AD, 0x00AE, 0x0407,
	0x00B0, 0x00B1, 0x0406, 0x0456, 0x0491, 0x00B5, 0x00B6, 0x00B7,
	0x0451, 0x2116, 0x0454, 0x00BB, 0x0458, 0x0405, 0x0455, 0x0457,
	0x0410, 0x0411, 0x0412, 0x0413, 0x0414, 0x0415, 0x0416, 0x0417,
	0x0418, 0x0419, 0x041A, 0x041B, 0x041C, 0x041D, 0x041E, 0x041F,
	0x0420, 0x0421, 0x0422, 0x0423, 0x0424, 0x0425, 0x0426, 0x0427,
	0x0428, 0x0429, 0x042A, 0x042B, 0x042C, 0x042D, 0x042E, 0x042F,
	0x0430, 0x0431, 0x0432, 0x0433, 0x0434, 0x0435, 0x0436, 0x0437,
	0x0438, 0x0439, 0x043A, 0x043B, 0x043C, 0x043D, 0x043E, 0x043F,
	0x0440, 0x0441, 0x0442, 0x0443, 0x0444, 0x0445, 0x0446, 0x0447,
	0x0448, 0x0449, 0x044A, 0x044B, 0x044C, 0x044D, 0x044E, 0x044F,
}

var rtfSkipDestinations = map[string]bool{
	"fonttbl": true, "colortbl": true, "stylesheet": true, "info": true,
	"pict": true, "object": true, "header": true, "footer": true,
	"headerl": true, "headerr": true, "headerf": true,
	"footerl": true, "footerr": true, "footerf": true,
	"listtable": true, "listoverridetable": true, "revtbl": true,
	"rsidtbl": true, "mmathPr": true, "themedata": true,
	"colorschememapping": true, "latentstyles": true, "datastore": true,
	"xmlnstbl": true, "fldinst": true, "datafield": true, "generator": true,
}

type rtfState struct {
	uc        int
	skip      bool
	bold      bool
	italic    bool
	underline bool
	strike    bool
}

func parseRtfBlocks(absPath string) ([]DocBlock, error) {
	data, err := readFileLimited(absPath, maxDocXMLBytes)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(strings.TrimSpace(string(data[:minInt(len(data), 64)])), "{\\rtf") {
		return nil, errors.New("файл не похож на корректный RTF-документ")
	}

	codePage := 1251
	stack := []rtfState{{uc: 1}}
	cur := func() *rtfState { return &stack[len(stack)-1] }

	var blocks []DocBlock
	var curSpans []DocSpan
	var curRun strings.Builder
	runBold, runItalic, runUnder, runStrike := false, false, false, false

	flushRun := func() {
		if curRun.Len() == 0 {
			return
		}
		curSpans = append(curSpans, DocSpan{
			Text:      curRun.String(),
			Bold:      runBold,
			Italic:    runItalic,
			Underline: runUnder,
			Strike:    runStrike,
		})
		curRun.Reset()
	}

	syncStyle := func() {
		st := cur()
		if st.bold != runBold || st.italic != runItalic || st.underline != runUnder || st.strike != runStrike {
			flushRun()
			runBold, runItalic, runUnder, runStrike = st.bold, st.italic, st.underline, st.strike
		}
	}

	flushPara := func() {
		flushRun()
		if !spansHaveContent(curSpans) {
			blocks = append(blocks, DocBlock{Kind: "blank"})
		} else {
			cp := make([]DocSpan, len(curSpans))
			copy(cp, curSpans)
			blocks = append(blocks, DocBlock{Kind: "p", Spans: cp})
		}
		curSpans = curSpans[:0]
	}

	n := len(data)
	i := 0
	skipChars := 0

	for i < n {
		ch := data[i]
		switch ch {
		case '{':
			top := *cur()
			stack = append(stack, top)
			i++
		case '}':
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			i++
		case '\r', '\n':
			i++
		case '\\':
			i++
			if i >= n {
				break
			}
			next := data[i]
			if next == '\'' {
				i++
				if i+1 < n {
					if val, err := strconv.ParseUint(string(data[i:i+2]), 16, 8); err == nil {
						i += 2
						if skipChars > 0 {
							skipChars--
						} else if !cur().skip {
							syncStyle()
							curRun.WriteRune(decodeRTFByte(byte(val), codePage))
						}
					}
				}
				continue
			}

			if !isASCIILetter(next) {
				i++
				if next == '*' {
					cur().skip = true
					continue
				}
				if skipChars > 0 {
					skipChars--
					continue
				}
				if cur().skip {
					continue
				}
				syncStyle()
				switch next {
				case '\\', '{', '}':
					curRun.WriteByte(next)
				case '~':
					curRun.WriteRune('\u00a0')
				case '_':
					curRun.WriteByte('-')
				case '\r', '\n':
					flushPara()
				}
				continue
			}

			wordStart := i
			for i < n && isASCIILetter(data[i]) {
				i++
			}
			word := string(data[wordStart:i])

			hasParam := false
			param := 0
			if i < n && (data[i] == '-' || (data[i] >= '0' && data[i] <= '9')) {
				numStart := i
				if data[i] == '-' {
					i++
				}
				for i < n && data[i] >= '0' && data[i] <= '9' {
					i++
				}
				if v, err := strconv.Atoi(string(data[numStart:i])); err == nil {
					hasParam = true
					param = v
				}
			}
			if i < n && data[i] == ' ' {
				i++
			}

			if word == "ansicpg" && hasParam {
				codePage = param
				continue
			}
			if word == "uc" && hasParam && param >= 0 && param <= 8 {
				cur().uc = param
				continue
			}
			if rtfSkipDestinations[word] {
				cur().skip = true
				continue
			}
			if cur().skip {
				continue
			}

			switch word {
			case "par":
				flushPara()
			case "line":
				flushRun()
				curSpans = append(curSpans, DocSpan{Break: true})
			case "tab":
				flushRun()
				curSpans = append(curSpans, DocSpan{Tab: true})
			case "emdash":
				syncStyle()
				curRun.WriteRune('\u2014')
			case "endash":
				syncStyle()
				curRun.WriteRune('\u2013')
			case "bullet":
				syncStyle()
				curRun.WriteRune('\u2022')
			case "lquote":
				syncStyle()
				curRun.WriteRune('\u2018')
			case "rquote":
				syncStyle()
				curRun.WriteRune('\u2019')
			case "ldblquote":
				syncStyle()
				curRun.WriteRune('\u201c')
			case "rdblquote":
				syncStyle()
				curRun.WriteRune('\u201d')
			case "b":
				cur().bold = !hasParam || param != 0
			case "i":
				cur().italic = !hasParam || param != 0
			case "ul":
				cur().underline = !hasParam || param != 0
			case "ulnone":
				cur().underline = false
			case "strike":
				cur().strike = !hasParam || param != 0
			case "plain":
				st := cur()
				st.bold, st.italic, st.underline, st.strike = false, false, false, false
			case "u":
				if hasParam {
					code := param
					if code < 0 {
						code += 65536
					}
					syncStyle()
					curRun.WriteRune(rune(code))
					skipChars = cur().uc
				}
			}
		default:
			i++
			if skipChars > 0 {
				skipChars--
				continue
			}
			if cur().skip {
				continue
			}
			syncStyle()
			curRun.WriteRune(decodeRTFByte(ch, codePage))
		}
	}

	flushRun()
	if len(curSpans) > 0 {
		flushPara()
	}

	if len(blocks) == 0 {
		return []DocBlock{{Kind: "empty", EmptyText: "RTF-документ пустой или не содержит отображаемого текста."}}, nil
	}
	return blocks, nil
}

func decodeRTFByte(b byte, codePage int) rune {
	if b < 0x80 {
		return rune(b)
	}
	if codePage == 1252 {
		return rune(b)
	}
	return cp1251Table[b-0x80]
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func parseMarkdownBlocks(absPath string) ([]DocBlock, error) {
	data, err := readFileLimited(absPath, 5*1024*1024)
	if err != nil {
		return nil, err
	}
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")

	var blocks []DocBlock
	inCode := false
	var codeBuf strings.Builder
	var activeListKind string
	var activeListItems [][]DocBlock

	flushList := func() {
		if activeListKind != "" && len(activeListItems) > 0 {
			blocks = append(blocks, DocBlock{
				Kind:      activeListKind,
				ListItems: activeListItems,
			})
		}
		activeListKind = ""
		activeListItems = nil
	}

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, "```") {
			flushList()
			if !inCode {
				inCode = true
				codeBuf.Reset()
			} else {
				inCode = false
				blocks = append(blocks, DocBlock{Kind: "code", CodeText: codeBuf.String()})
			}
			continue
		}
		if inCode {
			codeBuf.WriteString(line + "\n")
			continue
		}

		if trimmed == "" {
			flushList()
			continue
		}

		if trimmed == "---" || trimmed == "***" || trimmed == "___" {
			flushList()
			blocks = append(blocks, DocBlock{Kind: "hr"})
			continue
		}

		if strings.HasPrefix(trimmed, "#") {
			level := 0
			for level < len(trimmed) && level < 6 && trimmed[level] == '#' {
				level++
			}
			if level > 0 && level < len(trimmed) && trimmed[level] == ' ' {
				flushList()
				title := strings.TrimSpace(trimmed[level+1:])
				blocks = append(blocks, DocBlock{
					Kind:  fmt.Sprintf("h%d", level),
					Spans: parseMarkdownSpans(title),
				})
				continue
			}
		}

		if strings.Contains(trimmed, "|") && idx+1 < len(lines) && isMarkdownTableSeparator(lines[idx+1]) {
			flushList()
			var rows []DocRow
			headers := splitMarkdownRow(trimmed)
			hCells := make([]DocCell, 0, len(headers))
			for _, h := range headers {
				hCells = append(hCells, DocCell{
					ColSpan: 1,
					RowSpan: 1,
					IsHead:  true,
					Blocks:  []DocBlock{{Kind: "p", Spans: parseMarkdownSpans(h)}},
				})
			}
			rows = append(rows, DocRow{Cells: hCells})
			idx += 2
			for idx < len(lines) && strings.Contains(lines[idx], "|") && strings.TrimSpace(lines[idx]) != "" {
				cells := splitMarkdownRow(lines[idx])
				rCells := make([]DocCell, 0, len(cells))
				for _, c := range cells {
					rCells = append(rCells, DocCell{
						ColSpan: 1,
						RowSpan: 1,
						Blocks:  []DocBlock{{Kind: "p", Spans: parseMarkdownSpans(c)}},
					})
				}
				rows = append(rows, DocRow{Cells: rCells})
				idx++
			}
			idx--
			blocks = append(blocks, DocBlock{Kind: "table", TableRows: rows})
			continue
		}

		if strings.HasPrefix(trimmed, ">") {
			flushList()
			quote := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			blocks = append(blocks, DocBlock{Kind: "quote", Spans: parseMarkdownSpans(quote)})
			continue
		}

		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ") {
			if activeListKind != "ul" {
				flushList()
				activeListKind = "ul"
			}
			activeListItems = append(activeListItems, []DocBlock{{Kind: "p", Spans: parseMarkdownSpans(strings.TrimSpace(trimmed[2:]))}})
			continue
		}

		if item, ok := cutOrderedListPrefix(trimmed); ok {
			if activeListKind != "ol" {
				flushList()
				activeListKind = "ol"
			}
			activeListItems = append(activeListItems, []DocBlock{{Kind: "p", Spans: parseMarkdownSpans(item)}})
			continue
		}

		flushList()
		blocks = append(blocks, DocBlock{Kind: "p", Spans: parseMarkdownSpans(trimmed)})
	}

	if inCode {
		blocks = append(blocks, DocBlock{Kind: "code", CodeText: codeBuf.String()})
	}
	flushList()

	if len(blocks) == 0 {
		return []DocBlock{{Kind: "empty", EmptyText: "Файл пустой."}}, nil
	}
	return blocks, nil
}

func isMarkdownTableSeparator(line string) bool {
	s := strings.TrimSpace(line)
	if !strings.Contains(s, "-") || !strings.Contains(s, "|") {
		return false
	}
	for _, r := range s {
		if r != '|' && r != '-' && r != ':' && r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

func splitMarkdownRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	parts := strings.Split(s, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func cutOrderedListPrefix(s string) (string, bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i+1 >= len(s) || (s[i] != '.' && s[i] != ')') || s[i+1] != ' ' {
		return "", false
	}
	return strings.TrimSpace(s[i+2:]), true
}

func parseMarkdownSpans(raw string) []DocSpan {
	var spans []DocSpan
	var buf strings.Builder
	flush := func() {
		if buf.Len() > 0 {
			spans = append(spans, DocSpan{Text: buf.String()})
			buf.Reset()
		}
	}

	n := len(raw)
	for i := 0; i < n; {
		if raw[i] == '`' {
			end := strings.IndexByte(raw[i+1:], '`')
			if end != -1 {
				flush()
				spans = append(spans, DocSpan{Text: raw[i+1 : i+1+end], Code: true})
				i = i + 2 + end
				continue
			}
		}
		if i+1 < n && raw[i] == '*' && raw[i+1] == '*' {
			end := strings.Index(raw[i+2:], "**")
			if end != -1 {
				flush()
				spans = append(spans, DocSpan{Text: raw[i+2 : i+2+end], Bold: true})
				i = i + 4 + end
				continue
			}
		}
		if i+1 < n && raw[i] == '~' && raw[i+1] == '~' {
			end := strings.Index(raw[i+2:], "~~")
			if end != -1 {
				flush()
				spans = append(spans, DocSpan{Text: raw[i+2 : i+2+end], Strike: true})
				i = i + 4 + end
				continue
			}
		}
		if raw[i] == '*' {
			end := strings.IndexByte(raw[i+1:], '*')
			if end != -1 && end > 0 {
				flush()
				spans = append(spans, DocSpan{Text: raw[i+1 : i+1+end], Italic: true})
				i = i + 2 + end
				continue
			}
		}
		buf.WriteByte(raw[i])
		i++
	}
	flush()
	return spans
}
