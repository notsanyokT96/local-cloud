package main

import (
	"archive/zip"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
)

const (
	maxPreviewSheets = 20
	maxSheetRows     = 500
	maxSheetCols     = 50
)

type parsedSheet struct {
	Name      string
	Rows      [][]string
	TruncRows bool
	TruncCols bool
}

type SheetCellView struct {
	Lines []string
}

type SheetRowView struct {
	Number int
	Cells  []SheetCellView
}

type SheetView struct {
	Index     int
	Name      string
	ColNames  []string
	Rows      []SheetRowView
	TruncNote string
}

type SheetsViewData struct {
	Sheets []SheetView
}

func extractSheetsFromFile(absPath, logicalFilename string, rowLimit, colLimit int) ([]parsedSheet, error) {
	switch strings.ToLower(path.Ext(logicalFilename)) {
	case ".xlsx":
		return extractXlsxSheets(absPath, rowLimit, colLimit)
	case ".ods":
		return extractOdsSheets(absPath, rowLimit, colLimit)
	case ".csv":
		return extractDelimitedSheets(absPath, 0, rowLimit, colLimit)
	case ".tsv":
		return extractDelimitedSheets(absPath, '\t', rowLimit, colLimit)
	default:
		return nil, errors.New("неподдерживаемый формат таблицы")
	}
}

func buildSheetsViewData(sheets []parsedSheet) *SheetsViewData {
	views := make([]SheetView, 0, len(sheets))
	for idx, sh := range sheets {
		maxCols := 0
		for _, r := range sh.Rows {
			if len(r) > maxCols {
				maxCols = len(r)
			}
		}

		colNames := make([]string, maxCols)
		for c := 0; c < maxCols; c++ {
			colNames[c] = indexToColLetters(c)
		}

		rowViews := make([]SheetRowView, 0, len(sh.Rows))
		for rIdx, row := range sh.Rows {
			cells := make([]SheetCellView, maxCols)
			for c := 0; c < maxCols; c++ {
				val := ""
				if c < len(row) {
					val = row[c]
				}
				cells[c] = SheetCellView{Lines: strings.Split(val, "\n")}
			}
			rowViews = append(rowViews, SheetRowView{
				Number: rIdx + 1,
				Cells:  cells,
			})
		}

		truncNote := ""
		if sh.TruncRows || sh.TruncCols {
			notes := make([]string, 0, 2)
			if sh.TruncRows {
				notes = append(notes, fmt.Sprintf("показаны первые %d строк", maxSheetRows))
			}
			if sh.TruncCols {
				notes = append(notes, fmt.Sprintf("первые %d столбцов", maxSheetCols))
			}
			truncNote = "Для быстрого предпросмотра " + strings.Join(notes, " и ") + ". Полный файл доступен по кнопке «Скачать»."
		}

		views = append(views, SheetView{
			Index:     idx,
			Name:      sh.Name,
			ColNames:  colNames,
			Rows:      rowViews,
			TruncNote: truncNote,
		})
	}
	return &SheetsViewData{Sheets: views}
}

func trimSheetRows(rows [][]string) [][]string {
	for len(rows) > 0 && isRowEmpty(rows[len(rows)-1]) {
		rows = rows[:len(rows)-1]
	}
	maxCol := 0
	for _, r := range rows {
		lastNonEmpty := len(r)
		for lastNonEmpty > 0 && strings.TrimSpace(r[lastNonEmpty-1]) == "" {
			lastNonEmpty--
		}
		if lastNonEmpty > maxCol {
			maxCol = lastNonEmpty
		}
	}
	if maxCol == 0 {
		return nil
	}
	for i := range rows {
		if len(rows[i]) > maxCol {
			rows[i] = rows[i][:maxCol]
		}
	}
	return rows
}

func isRowEmpty(row []string) bool {
	for _, c := range row {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

func indexToColLetters(idx int) string {
	var chars []byte
	for n := idx + 1; n > 0; {
		n--
		chars = append(chars, byte('A'+(n%26)))
		n /= 26
	}
	for l, r := 0, len(chars)-1; l < r; l, r = l+1, r-1 {
		chars[l], chars[r] = chars[r], chars[l]
	}
	return string(chars)
}

func colRefToIndex(cellRef string) int {
	col := 0
	found := false
	for i := 0; i < len(cellRef); i++ {
		ch := cellRef[i]
		if ch >= 'A' && ch <= 'Z' {
			col = col*26 + int(ch-'A'+1)
			found = true
		} else if ch >= 'a' && ch <= 'z' {
			col = col*26 + int(ch-'a'+1)
			found = true
		} else {
			break
		}
	}
	if !found {
		return -1
	}
	return col - 1
}

type xlsxSheetMeta struct {
	Name   string
	Target string
}

func parseXlsxView(absPath string) (*SheetsViewData, error) {
	sheets, err := extractXlsxSheets(absPath, maxSheetRows, maxSheetCols)
	if err != nil {
		return nil, err
	}
	return buildSheetsViewData(sheets), nil
}

func extractXlsxSheets(absPath string, rowLimit, colLimit int) ([]parsedSheet, error) {
	zr, err := zip.OpenReader(absPath)
	if err != nil {
		return nil, errors.New("не удалось открыть .xlsx как ZIP-архив (возможно, файл защищён паролем или повреждён)")
	}
	defer zr.Close()

	sharedStrings := parseXlsxSharedStrings(zr)
	metas := discoverXlsxSheets(zr)
	if len(metas) == 0 {
		return nil, errors.New("внутри .xlsx не найдены листы (xl/worksheets/*.xml)")
	}

	if len(metas) > maxPreviewSheets {
		metas = metas[:maxPreviewSheets]
	}

	sheets := make([]parsedSheet, 0, len(metas))
	for _, m := range metas {
		xmlData, err := readZipFileLimited(zr, m.Target, maxDocXMLBytes)
		if err != nil {
			continue
		}
		sh, err := parseXlsxWorksheet(m.Name, xmlData, sharedStrings, rowLimit, colLimit)
		if err != nil {
			continue
		}
		sheets = append(sheets, sh)
	}

	return sheets, nil
}

func parseXlsxSharedStrings(zr *zip.ReadCloser) []string {
	data, err := readZipFileLimited(zr, "xl/sharedStrings.xml", maxDocXMLBytes)
	if err != nil {
		return nil
	}
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	var list []string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if ok && se.Name.Local == "si" {
			list = append(list, readXlsxRichText(dec, "si"))
		}
	}
	return list
}

func readXlsxRichText(dec *xml.Decoder, endTag string) string {
	var sb strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return sb.String()
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				txt, _ := readElementText(dec, "t")
				sb.WriteString(txt)
			case "r":
				sb.WriteString(readXlsxRichText(dec, "r"))
			default:
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == endTag {
				return sb.String()
			}
		}
	}
}

func discoverXlsxSheets(zr *zip.ReadCloser) []xlsxSheetMeta {
	rels := parseZipRelationships(zr, "xl/_rels/workbook.xml.rels", "xl")
	wbXML, err := readZipFileLimited(zr, "xl/workbook.xml", 2*1024*1024)
	var metas []xlsxSheetMeta

	if err == nil {
		dec := xml.NewDecoder(strings.NewReader(string(wbXML)))
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			se, ok := tok.(xml.StartElement)
			if ok && se.Name.Local == "sheet" {
				name, _ := getAttr(se.Attr, "name")
				rID, _ := getAttr(se.Attr, "id")
				if target, exists := rels[rID]; exists {
					if name == "" {
						name = path.Base(target)
					}
					metas = append(metas, xlsxSheetMeta{Name: name, Target: target})
				}
			}
		}
	}

	if len(metas) > 0 {
		return metas
	}

	for _, f := range zr.File {
		norm := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(f.Name, "\\", "/")), "/")
		lower := strings.ToLower(norm)
		if strings.HasPrefix(lower, "xl/worksheets/sheet") && strings.HasSuffix(lower, ".xml") {
			metas = append(metas, xlsxSheetMeta{
				Name:   strings.TrimSuffix(path.Base(norm), path.Ext(norm)),
				Target: norm,
			})
		}
	}
	sort.Slice(metas, func(i, j int) bool {
		return extractTrailingNum(metas[i].Target) < extractTrailingNum(metas[j].Target)
	})
	return metas
}

func parseXlsxWorksheet(name string, xmlData []byte, sharedStrings []string, rowLimit, colLimit int) (parsedSheet, error) {
	dec := xml.NewDecoder(strings.NewReader(string(xmlData)))
	var rows [][]string
	truncRows := false
	truncCols := false

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return parsedSheet{}, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "row" {
			continue
		}

		if len(rows) >= rowLimit {
			truncRows = true
			_ = dec.Skip()
			continue
		}

		row, rowTruncCols, err := parseXlsxRow(dec, sharedStrings, colLimit)
		if err != nil {
			return parsedSheet{}, err
		}
		if rowTruncCols {
			truncCols = true
		}
		rows = append(rows, row)
	}

	return parsedSheet{
		Name:      name,
		Rows:      trimSheetRows(rows),
		TruncRows: truncRows,
		TruncCols: truncCols,
	}, nil
}

func parseXlsxRow(dec *xml.Decoder, sharedStrings []string, colLimit int) ([]string, bool, error) {
	var cells []string
	truncCols := false
	nextCol := 0

	for {
		tok, err := dec.Token()
		if err != nil {
			return cells, truncCols, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "c" {
				if err := dec.Skip(); err != nil {
					return cells, truncCols, err
				}
				continue
			}

			ref, _ := getAttr(t.Attr, "r")
			cellType, _ := getAttr(t.Attr, "t")
			colIdx := colRefToIndex(ref)
			if colIdx < 0 {
				colIdx = nextCol
			}
			nextCol = colIdx + 1

			val, err := readXlsxCellValue(dec, cellType, sharedStrings)
			if err != nil {
				return cells, truncCols, err
			}

			if colIdx >= colLimit {
				if strings.TrimSpace(val) != "" {
					truncCols = true
				}
				continue
			}

			for len(cells) <= colIdx {
				cells = append(cells, "")
			}
			cells[colIdx] = val

		case xml.EndElement:
			if t.Name.Local == "row" {
				return cells, truncCols, nil
			}
		}
	}
}

func readXlsxCellValue(dec *xml.Decoder, cellType string, sharedStrings []string) (string, error) {
	var rawV string
	var inlineStr string

	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "v":
				txt, err := readElementText(dec, "v")
				if err != nil {
					return "", err
				}
				rawV = txt
			case "is":
				inlineStr = readXlsxRichText(dec, "is")
			default:
				if err := dec.Skip(); err != nil {
					return "", err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "c" {
				switch cellType {
				case "s":
					if idx, err := strconv.Atoi(strings.TrimSpace(rawV)); err == nil && idx >= 0 && idx < len(sharedStrings) {
						return sharedStrings[idx], nil
					}
					return rawV, nil
				case "b":
					if strings.TrimSpace(rawV) == "1" {
						return "TRUE", nil
					}
					return "FALSE", nil
				case "inlineStr":
					return inlineStr, nil
				default:
					return rawV, nil
				}
			}
		}
	}
}

func parseOdsView(absPath string) (*SheetsViewData, error) {
	sheets, err := extractOdsSheets(absPath, maxSheetRows, maxSheetCols)
	if err != nil {
		return nil, err
	}
	return buildSheetsViewData(sheets), nil
}

func extractOdsSheets(absPath string, rowLimit, colLimit int) ([]parsedSheet, error) {
	zr, err := zip.OpenReader(absPath)
	if err != nil {
		return nil, errors.New("не удалось открыть .ods как ZIP-архив (возможно, файл зашифрован или повреждён)")
	}
	defer zr.Close()

	contentXML, err := readZipFileLimited(zr, "content.xml", maxDocXMLBytes)
	if err != nil {
		return nil, errors.New("внутри .ods не найден content.xml")
	}

	dec := xml.NewDecoder(strings.NewReader(string(contentXML)))
	var sheets []parsedSheet

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("ошибка разбора ODS XML: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if ok && se.Name.Local == "table" {
			if len(sheets) >= maxPreviewSheets {
				_ = dec.Skip()
				continue
			}
			name, _ := getAttr(se.Attr, "name")
			if name == "" {
				name = fmt.Sprintf("Лист %d", len(sheets)+1)
			}
			sh, err := parseOdsSheet(dec, name, rowLimit, colLimit)
			if err != nil {
				return nil, err
			}
			sheets = append(sheets, sh)
		}
	}

	return sheets, nil
}

func parseOdsSheet(dec *xml.Decoder, name string, rowLimit, colLimit int) (parsedSheet, error) {
	var rows [][]string
	truncRows := false
	truncCols := false

	for {
		tok, err := dec.Token()
		if err != nil {
			return parsedSheet{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "table-header-rows":
			case "table-row":
				repeat := 1
				if repStr, ok := getAttr(t.Attr, "number-rows-repeated"); ok {
					if n, err := strconv.Atoi(repStr); err == nil && n > 1 {
						repeat = n
					}
				}
				row, rowTruncCols, err := parseOdsRow(dec, colLimit)
				if err != nil {
					return parsedSheet{}, err
				}
				if rowTruncCols {
					truncCols = true
				}

				if isRowEmpty(row) {
					if repeat > 2 {
						repeat = 1
					}
				} else if repeat > rowLimit {
					repeat = rowLimit
				}

				for r := 0; r < repeat; r++ {
					if len(rows) >= rowLimit {
						if !isRowEmpty(row) {
							truncRows = true
						}
						break
					}
					rowCopy := make([]string, len(row))
					copy(rowCopy, row)
					rows = append(rows, rowCopy)
				}
			default:
				if err := dec.Skip(); err != nil {
					return parsedSheet{}, err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "table" {
				return parsedSheet{
					Name:      name,
					Rows:      trimSheetRows(rows),
					TruncRows: truncRows,
					TruncCols: truncCols,
				}, nil
			}
		}
	}
}

func parseOdsRow(dec *xml.Decoder, colLimit int) ([]string, bool, error) {
	var cells []string
	truncCols := false

	for {
		tok, err := dec.Token()
		if err != nil {
			return cells, truncCols, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "table-cell" && t.Name.Local != "covered-table-cell" {
				if err := dec.Skip(); err != nil {
					return cells, truncCols, err
				}
				continue
			}

			repeat := 1
			if repStr, ok := getAttr(t.Attr, "number-columns-repeated"); ok {
				if n, err := strconv.Atoi(repStr); err == nil && n > 1 {
					repeat = n
				}
			}

			val := ""
			if t.Name.Local == "table-cell" {
				v, err := readOdsCellText(dec, "table-cell")
				if err != nil {
					return cells, truncCols, err
				}
				val = v
				if strings.TrimSpace(val) == "" {
					if ov, ok := getAttr(t.Attr, "value"); ok {
						val = ov
					} else if dv, ok := getAttr(t.Attr, "date-value"); ok {
						val = dv
					}
				}
			} else {
				if err := dec.Skip(); err != nil {
					return cells, truncCols, err
				}
			}

			isEmpty := strings.TrimSpace(val) == ""
			if isEmpty && len(cells)+repeat > colLimit {
				continue
			}

			for i := 0; i < repeat; i++ {
				if len(cells) >= colLimit {
					if !isEmpty {
						truncCols = true
					}
					break
				}
				cells = append(cells, val)
			}

		case xml.EndElement:
			if t.Name.Local == "table-row" {
				return cells, truncCols, nil
			}
		}
	}
}

func readOdsCellText(dec *xml.Decoder, endTag string) (string, error) {
	var parts []string
	var cur strings.Builder
	inP := false

	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.CharData:
			if inP {
				cur.Write(t)
			}
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				inP = true
				cur.Reset()
			case "s":
				if inP {
					count := 1
					if c, ok := getAttr(t.Attr, "c"); ok {
						if n, err := strconv.Atoi(c); err == nil && n > 0 && n <= 32 {
							count = n
						}
					}
					cur.WriteString(strings.Repeat(" ", count))
				}
			case "tab":
				if inP {
					cur.WriteString("\t")
				}
			case "line-break":
				if inP {
					cur.WriteString("\n")
				}
			}
		case xml.EndElement:
			if t.Name.Local == "p" {
				parts = append(parts, cur.String())
				inP = false
			} else if t.Name.Local == endTag {
				return strings.Join(parts, "\n"), nil
			}
		}
	}
}

func parseDelimitedView(absPath string, forcedComma rune) (*SheetsViewData, error) {
	sheets, err := extractDelimitedSheets(absPath, forcedComma, maxSheetRows, maxSheetCols)
	if err != nil {
		return nil, err
	}
	return buildSheetsViewData(sheets), nil
}

func extractDelimitedSheets(absPath string, forcedComma rune, rowLimit, colLimit int) ([]parsedSheet, error) {
	data, err := readFileLimited(absPath, 10*1024*1024)
	if err != nil {
		return nil, err
	}
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")

	comma := forcedComma
	if comma == 0 {
		comma = detectCSVDelimiter(text)
	}

	r := csv.NewReader(strings.NewReader(text))
	r.Comma = comma
	r.LazyQuotes = true
	r.FieldsPerRecord = -1

	var rows [][]string
	truncRows := false
	truncCols := false

	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("ошибка чтения CSV/TSV: %w", err)
		}
		if len(rows) >= rowLimit {
			truncRows = true
			break
		}
		if len(rec) > colLimit {
			rec = rec[:colLimit]
			truncCols = true
		}
		rows = append(rows, rec)
	}

	return []parsedSheet{
		{
			Name:      "Таблица",
			Rows:      trimSheetRows(rows),
			TruncRows: truncRows,
			TruncCols: truncCols,
		},
	}, nil
}

func detectCSVDelimiter(text string) rune {
	firstLine := text
	if idx := strings.IndexAny(text, "\r\n"); idx != -1 {
		firstLine = text[:idx]
	}
	semi, comma, tab := 0, 0, 0
	inQuotes := false
	for i := 0; i < len(firstLine); i++ {
		switch firstLine[i] {
		case '"':
			inQuotes = !inQuotes
		case ';':
			if !inQuotes {
				semi++
			}
		case ',':
			if !inQuotes {
				comma++
			}
		case '\t':
			if !inQuotes {
				tab++
			}
		}
	}
	if tab > comma && tab >= semi {
		return '\t'
	}
	if semi > comma {
		return ';'
	}
	return ','
}

func extractTrailingNum(p string) int {
	base := strings.TrimSuffix(path.Base(p), path.Ext(p))
	i := len(base)
	for i > 0 && base[i-1] >= '0' && base[i-1] <= '9' {
		i--
	}
	if i == len(base) {
		return 0
	}
	n, _ := strconv.Atoi(base[i:])
	return n
}
