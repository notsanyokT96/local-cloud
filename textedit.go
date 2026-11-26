package main

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const maxEditableTextBytes = 2 * 1024 * 1024

type TextLine struct {
	Number int
	Text   string
}

type TextViewData struct {
	Lines []TextLine
}

var editableTextExts = map[string]bool{
	".txt":        true,
	".md":         true,
	".markdown":   true,
	".csv":        true,
	".tsv":        true,
	".log":        true,
	".json":       true,
	".go":         true,
	".py":         true,
	".js":         true,
	".mjs":        true,
	".cjs":        true,
	".ts":         true,
	".tsx":        true,
	".jsx":        true,
	".css":        true,
	".html":       true,
	".htm":        true,
	".xml":        true,
	".yaml":       true,
	".yml":        true,
	".toml":       true,
	".ini":        true,
	".cfg":        true,
	".conf":       true,
	".env":        true,
	".sql":        true,
	".sh":         true,
	".bash":       true,
	".ps1":        true,
	".bat":        true,
	".cmd":        true,
	".c":          true,
	".h":          true,
	".cpp":        true,
	".hpp":        true,
	".rs":         true,
	".kt":         true,
	".java":       true,
	".cs":         true,
	".php":        true,
	".rb":         true,
	".gitignore":  true,
	".dockerfile": true,
}

var editableTextBaseNames = map[string]bool{
	"dockerfile": true,
	"makefile":   true,
	"readme":     true,
	"license":    true,
	".env":       true,
	".gitignore": true,
}

func isEditableTextFile(logicalFilename string) bool {
	ext := strings.ToLower(filepath.Ext(logicalFilename))
	if ext != "" && editableTextExts[ext] {
		return true
	}
	base := strings.ToLower(filepath.Base(logicalFilename))
	return editableTextBaseNames[base]
}

func plainTextFormatLabel(logicalFilename string) string {
	ext := strings.TrimPrefix(strings.ToUpper(filepath.Ext(logicalFilename)), ".")
	if ext != "" {
		return ext
	}
	return "TEXT"
}

func readEditableText(absDiskPath string) (string, bool, error) {
	data, err := readFileLimited(absDiskPath, maxEditableTextBytes)
	if err != nil {
		return "", false, err
	}
	if bytes.IndexByte(data, 0) != -1 {
		return "", false, errors.New("файл содержит бинарные данные и не может редактироваться как текст")
	}
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return text, true, nil
}

func parsePlainTextPreview(absDiskPath, logicalFilename string) (previewResult, error) {
	label := plainTextFormatLabel(logicalFilename)
	text, _, err := readEditableText(absDiskPath)
	if err != nil {
		return previewResult{
			ViewKind: "text",
			Format:   label,
			IsWide:   true,
		}, err
	}

	rawLines := strings.Split(text, "\n")
	if len(rawLines) > 1 && rawLines[len(rawLines)-1] == "" {
		rawLines = rawLines[:len(rawLines)-1]
	}
	lines := make([]TextLine, len(rawLines))
	for i, ln := range rawLines {
		lines[i] = TextLine{
			Number: i + 1,
			Text:   ln,
		}
	}

	return previewResult{
		ViewKind:  "text",
		Format:    label,
		IsWide:    true,
		TextData:  &TextViewData{Lines: lines},
		MetaExtra: fmt.Sprintf("%d строк", len(lines)),
	}, nil
}
