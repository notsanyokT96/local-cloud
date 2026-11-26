package main

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

const maxPreviewSlides = 100

type SlideCard struct {
	Badge  string
	Blocks []DocBlock
}

type SlidesViewData struct {
	Slides    []SlideCard
	TruncNote string
}

func parsePptxView(absPath string) (*SlidesViewData, error) {
	zr, err := zip.OpenReader(absPath)
	if err != nil {
		return nil, errors.New("не удалось открыть .pptx как ZIP-архив (возможно, файл зашифрован или повреждён)")
	}
	defer zr.Close()

	slidePaths := discoverPptxSlides(zr)
	if len(slidePaths) == 0 {
		return nil, errors.New("внутри .pptx не найдены слайды (ppt/slides/*.xml)")
	}

	budget := &imgBudget{}
	truncNote := ""
	if len(slidePaths) > maxPreviewSlides {
		slidePaths = slidePaths[:maxPreviewSlides]
		truncNote = fmt.Sprintf("Показаны первые %d слайдов. Полную презентацию можно скачать выше.", maxPreviewSlides)
	}

	slides := make([]SlideCard, 0, len(slidePaths))
	for idx, sp := range slidePaths {
		slideXML, err := readZipFileLimited(zr, sp, maxDocXMLBytes)
		if err != nil {
			continue
		}
		relsPath := path.Join(path.Dir(sp), "_rels", path.Base(sp)+".rels")
		rels := parseZipRelationships(zr, relsPath, path.Dir(sp))

		blocks := parsePptxSlideXML(zr, slideXML, rels, budget)
		slides = append(slides, SlideCard{
			Badge:  fmt.Sprintf("Слайд %d", idx+1),
			Blocks: blocks,
		})
	}

	return &SlidesViewData{
		Slides:    slides,
		TruncNote: truncNote,
	}, nil
}

func discoverPptxSlides(zr *zip.ReadCloser) []string {
	rels := parseZipRelationships(zr, "ppt/_rels/presentation.xml.rels", "ppt")
	presXML, err := readZipFileLimited(zr, "ppt/presentation.xml", 2*1024*1024)
	var ordered []string

	if err == nil {
		dec := xml.NewDecoder(strings.NewReader(string(presXML)))
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			se, ok := tok.(xml.StartElement)
			if ok && se.Name.Local == "sldId" {
				if rID, ok := getAttr(se.Attr, "id"); ok {
					if target, exists := rels[rID]; exists {
						ordered = append(ordered, target)
					}
				}
			}
		}
	}

	if len(ordered) > 0 {
		return ordered
	}

	for _, f := range zr.File {
		norm := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(f.Name, "\\", "/")), "/")
		lower := strings.ToLower(norm)
		if strings.HasPrefix(lower, "ppt/slides/slide") && strings.HasSuffix(lower, ".xml") {
			ordered = append(ordered, norm)
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		return extractTrailingNum(ordered[i]) < extractTrailingNum(ordered[j])
	})
	return ordered
}

func parsePptxSlideXML(zr *zip.ReadCloser, slideXML []byte, rels map[string]string, budget *imgBudget) []DocBlock {
	dec := xml.NewDecoder(strings.NewReader(string(slideXML)))
	var blocks []DocBlock

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "sp":
			parsePptxShape(dec, &blocks)
		case "tbl":
			if tbl, ok := parsePptxTable(dec); ok {
				blocks = append(blocks, tbl)
			}
		case "pic":
			parsePptxPicture(dec, &blocks, zr, rels, budget)
		}
	}
	return blocks
}

func parsePptxShape(dec *xml.Decoder, out *[]DocBlock) {
	phType := ""
	var shapeBlocks []DocBlock

	for {
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "ph":
				if v, ok := getAttr(t.Attr, "type"); ok {
					phType = strings.ToLower(v)
				}
				_ = dec.Skip()
			case "txBody":
				parseDrawingMLTextBody(dec, &shapeBlocks, phType)
			}
		case xml.EndElement:
			if t.Name.Local == "sp" {
				*out = append(*out, shapeBlocks...)
				return
			}
		}
	}
}

func parseDrawingMLTextBody(dec *xml.Decoder, out *[]DocBlock, phType string) {
	isTitle := phType == "title" || phType == "ctrtitle"
	isSub := phType == "subtitle"

	for {
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "p" {
				spans := parseDrawingMLParagraph(dec)
				if !spansHaveContent(spans) {
					continue
				}
				kind := "p"
				if isTitle {
					kind = "slide-title"
				} else if isSub {
					kind = "slide-subtitle"
				}
				*out = append(*out, DocBlock{Kind: kind, Spans: spans})
			} else {
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "txBody" {
				return
			}
		}
	}
}

func parseDrawingMLParagraph(dec *xml.Decoder) []DocSpan {
	var spans []DocSpan
	for {
		tok, err := dec.Token()
		if err != nil {
			return spans
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "r", "fld":
				if sp, ok := parseDrawingMLRun(dec, t.Name.Local); ok {
					spans = append(spans, sp)
				}
			case "br":
				spans = append(spans, DocSpan{Break: true})
				_ = dec.Skip()
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "p" {
				return spans
			}
		}
	}
}

func parseDrawingMLRun(dec *xml.Decoder, endTag string) (DocSpan, bool) {
	var bold, italic, underline, strike bool
	var txtBuf strings.Builder

	for {
		tok, err := dec.Token()
		if err != nil {
			return DocSpan{}, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "rPr":
				if v, ok := getAttr(t.Attr, "b"); ok && (v == "1" || strings.EqualFold(v, "true")) {
					bold = true
				}
				if v, ok := getAttr(t.Attr, "i"); ok && (v == "1" || strings.EqualFold(v, "true")) {
					italic = true
				}
				if v, ok := getAttr(t.Attr, "u"); ok && v != "" && !strings.EqualFold(v, "none") {
					underline = true
				}
				if v, ok := getAttr(t.Attr, "strike"); ok && v != "" && !strings.EqualFold(v, "noStrike") {
					strike = true
				}
				_ = dec.Skip()
			case "t":
				txt, _ := readElementText(dec, "t")
				txtBuf.WriteString(txt)
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == endTag {
				if txtBuf.Len() == 0 {
					return DocSpan{}, false
				}
				return DocSpan{
					Text:      txtBuf.String(),
					Bold:      bold,
					Italic:    italic,
					Underline: underline,
					Strike:    strike,
				}, true
			}
		}
	}
}

func parsePptxTable(dec *xml.Decoder) (DocBlock, bool) {
	var rows []DocRow
	for {
		tok, err := dec.Token()
		if err != nil {
			return DocBlock{}, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "tr" {
				rows = append(rows, parsePptxTableRow(dec))
			} else {
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "tbl" {
				return DocBlock{Kind: "table", TableRows: rows}, len(rows) > 0
			}
		}
	}
}

func parsePptxTableRow(dec *xml.Decoder) DocRow {
	var cells []DocCell
	for {
		tok, err := dec.Token()
		if err != nil {
			return DocRow{Cells: cells}
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "tc" {
				var cellBlocks []DocBlock
				parsePptxTableCell(dec, &cellBlocks)
				cells = append(cells, DocCell{ColSpan: 1, RowSpan: 1, Blocks: cellBlocks})
			} else {
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "tr" {
				return DocRow{Cells: cells}
			}
		}
	}
}

func parsePptxTableCell(dec *xml.Decoder, out *[]DocBlock) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "txBody" {
				parseDrawingMLTextBody(dec, out, "")
			} else {
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "tc" {
				return
			}
		}
	}
}

func parsePptxPicture(dec *xml.Decoder, out *[]DocBlock, zr *zip.ReadCloser, rels map[string]string, budget *imgBudget) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "blip" {
				if rID, ok := getAttr(t.Attr, "embed"); ok {
					if target, exists := rels[rID]; exists {
						if uri := budget.loadDataURI(zr, target); uri != "" {
							*out = append(*out, DocBlock{Kind: "img", ImageSrc: uri})
						}
					}
				}
			}
		case xml.EndElement:
			if t.Name.Local == "pic" {
				return
			}
		}
	}
}

func parseOdpView(absPath string) (*SlidesViewData, error) {
	zr, err := zip.OpenReader(absPath)
	if err != nil {
		return nil, errors.New("не удалось открыть .odp как ZIP-архив (возможно, файл зашифрован или повреждён)")
	}
	defer zr.Close()

	contentXML, err := readZipFileLimited(zr, "content.xml", maxDocXMLBytes)
	if err != nil {
		return nil, errors.New("внутри .odp не найден content.xml")
	}

	p := &odtParser{
		zr:     zr,
		styles: make(map[string]odtStyle),
		budget: &imgBudget{},
	}

	dec := xml.NewDecoder(strings.NewReader(string(contentXML)))
	var slides []SlideCard
	slideNum := 0
	truncNote := ""

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("ошибка разбора ODP XML: %w", err)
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
		case "page":
			if slideNum >= maxPreviewSlides {
				truncNote = fmt.Sprintf("Показаны первые %d слайдов. Полную презентацию можно скачать выше.", maxPreviewSlides)
				_ = dec.Skip()
				continue
			}
			slideNum++
			pageName, _ := getAttr(se.Attr, "name")
			var slideBlocks []DocBlock
			if err := parseOdpSlideContent(dec, p, &slideBlocks, "page", false); err != nil {
				return nil, err
			}

			label := fmt.Sprintf("Слайд %d", slideNum)
			if pageName != "" && !strings.EqualFold(pageName, fmt.Sprintf("page%d", slideNum)) {
				label += " — " + pageName
			}
			slides = append(slides, SlideCard{
				Badge:  label,
				Blocks: slideBlocks,
			})
		}
	}

	return &SlidesViewData{
		Slides:    slides,
		TruncNote: truncNote,
	}, nil
}

func parseOdpSlideContent(dec *xml.Decoder, p *odtParser, out *[]DocBlock, endTag string, asTitle bool) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "frame", "custom-shape", "g":
				classAttr, _ := getAttr(t.Attr, "class")
				childTitle := asTitle || strings.EqualFold(classAttr, "title")
				if err := parseOdpSlideContent(dec, p, out, t.Name.Local, childTitle); err != nil {
					return err
				}
			case "text-box":
				var tbBlocks []DocBlock
				if err := p.parseBlocks(dec, &tbBlocks, "text-box"); err != nil {
					return err
				}
				if asTitle {
					for i := range tbBlocks {
						if tbBlocks[i].Kind == "p" {
							tbBlocks[i].Kind = "slide-title"
						}
					}
				}
				*out = append(*out, tbBlocks...)
			case "image":
				if href, ok := getAttr(t.Attr, "href"); ok && href != "" {
					if uri := p.budget.loadDataURI(p.zr, href); uri != "" {
						*out = append(*out, DocBlock{Kind: "img", ImageSrc: uri})
					}
				}
				if err := dec.Skip(); err != nil {
					return err
				}
			case "table":
				blk, err := p.parseTable(dec)
				if err != nil {
					return err
				}
				*out = append(*out, blk)
			case "p":
				styleName, _ := getAttr(t.Attr, "style-name")
				kind := "p"
				if asTitle {
					kind = "slide-title"
				}
				blk, ok, err := p.parseTextBlock(dec, kind, "p", styleName)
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
