package main

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxCodePreviewBytes = 2 * 1024 * 1024

type codeLang int

const (
	langNone codeLang = iota
	langGo
	langCS
	langJS
)

type CodeToken struct {
	Kind string
	Text string
}

type CodeLine struct {
	Number int
	Tokens []CodeToken
}

type CodeViewData struct {
	Lines []CodeLine
}

func detectCodeLanguage(logicalFilename string) (codeLang, string) {
	switch strings.ToLower(filepath.Ext(logicalFilename)) {
	case ".go":
		return langGo, "GO"
	case ".cs":
		return langCS, "C#"
	case ".js", ".mjs", ".cjs", ".jsx":
		return langJS, "JS"
	default:
		return langNone, ""
	}
}

func isCodePreviewFile(logicalFilename string) bool {
	lang, _ := detectCodeLanguage(logicalFilename)
	return lang != langNone
}

func parseCodePreview(absDiskPath, logicalFilename string) (previewResult, error) {
	lang, label := detectCodeLanguage(logicalFilename)
	if lang == langNone {
		return previewResult{}, errors.New("язык не поддерживается подсветкой синтаксиса")
	}

	data, err := readFileLimited(absDiskPath, maxCodePreviewBytes)
	if err != nil {
		return previewResult{Format: label, ViewKind: "code", IsWide: true, IsCode: true}, err
	}

	if bytes.IndexByte(data, 0) != -1 {
		return previewResult{Format: label, ViewKind: "code", IsWide: true, IsCode: true}, errors.New("файл содержит бинарные данные, а не текстовый исходный код")
	}

	src := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.ReplaceAll(src, "\r", "\n")

	var tokens []CodeToken
	switch lang {
	case langGo:
		tokens = tokenizeGo(src)
	case langCS:
		tokens = tokenizeCS(src)
	case langJS:
		tokens = tokenizeJS(src, 0)
	}

	lines := buildCodeLines(tokens)
	return previewResult{
		ViewKind:  "code",
		CodeData:  &CodeViewData{Lines: lines},
		Format:    label,
		IsWide:    true,
		IsCode:    true,
		MetaExtra: fmt.Sprintf("%d строк", len(lines)),
	}, nil
}

func buildCodeLines(tokens []CodeToken) []CodeLine {
	rawLines := [][]CodeToken{{}}

	appendTok := func(kind, text string) {
		if text == "" {
			return
		}
		idx := len(rawLines) - 1
		rawLines[idx] = append(rawLines[idx], CodeToken{Kind: kind, Text: text})
	}

	for _, tok := range tokens {
		if !strings.ContainsRune(tok.Text, '\n') {
			appendTok(tok.Kind, tok.Text)
			continue
		}
		parts := strings.Split(tok.Text, "\n")
		for idx, part := range parts {
			if idx > 0 {
				rawLines = append(rawLines, []CodeToken{})
			}
			appendTok(tok.Kind, part)
		}
	}

	if len(rawLines) > 1 && len(rawLines[len(rawLines)-1]) == 0 {
		rawLines = rawLines[:len(rawLines)-1]
	}

	out := make([]CodeLine, len(rawLines))
	for i, toks := range rawLines {
		out[i] = CodeLine{
			Number: i + 1,
			Tokens: toks,
		}
	}
	return out
}

func isIdentStart(r rune) bool {
	return r == '_' || unicode.IsLetter(r)
}

func isIdentPart(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isJSIdentStart(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r)
}

func isJSIdentPart(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func scanQuotedString(src string, start int, quote byte, allowMultiline bool) int {
	n := len(src)
	i := start + 1
	for i < n {
		ch := src[i]
		if ch == '\\' {
			if i+1 < n {
				i += 2
				continue
			}
			return n
		}
		if ch == quote {
			return i + 1
		}
		if !allowMultiline && ch == '\n' {
			return i
		}
		i++
	}
	return n
}

func scanBlockComment(src string, start int) int {
	n := len(src)
	i := start + 2
	for i+1 < n {
		if src[i] == '*' && src[i+1] == '/' {
			return i + 2
		}
		i++
	}
	return n
}

func scanLineToEnd(src string, start int) int {
	n := len(src)
	i := start
	for i < n && src[i] != '\n' {
		i++
	}
	return i
}

func scanNumberLiteral(src string, start int, allowBigInt bool) int {
	n := len(src)
	i := start
	if src[i] == '0' && i+1 < n {
		nxt := src[i+1]
		if nxt == 'x' || nxt == 'X' || nxt == 'b' || nxt == 'B' || nxt == 'o' || nxt == 'O' {
			i += 2
			for i < n && (isHexDigit(src[i]) || src[i] == '_') {
				i++
			}
			for i < n && isNumSuffix(src[i], allowBigInt) {
				i++
			}
			return i
		}
	}

	seenDot := false
	seenExp := false
	for i < n {
		ch := src[i]
		if (ch >= '0' && ch <= '9') || ch == '_' {
			i++
			continue
		}
		if ch == '.' && !seenDot && !seenExp && i+1 < n && src[i+1] >= '0' && src[i+1] <= '9' {
			seenDot = true
			i++
			continue
		}
		if (ch == 'e' || ch == 'E') && !seenExp {
			seenExp = true
			i++
			if i < n && (src[i] == '+' || src[i] == '-') {
				i++
			}
			continue
		}
		break
	}
	for i < n && isNumSuffix(src[i], allowBigInt) {
		i++
	}
	return i
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isNumSuffix(b byte, allowBigInt bool) bool {
	if allowBigInt && b == 'n' {
		return true
	}
	switch b {
	case 'u', 'U', 'l', 'L', 'f', 'F', 'd', 'D', 'm', 'M', 'i':
		return true
	default:
		return false
	}
}

func isFollowedByCallParen(src string, pos int) bool {
	n := len(src)
	i := pos
	for i < n && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	return i < n && src[i] == '('
}

func isOperatorChar(b byte) bool {
	switch b {
	case '+', '-', '*', '/', '%', '=', '!', '<', '>', '&', '|', '^', '~', '?', ':', '.':
		return true
	default:
		return false
	}
}

var goKeywords = map[string]bool{
	"break": true, "case": true, "chan": true, "const": true, "continue": true,
	"default": true, "defer": true, "else": true, "fallthrough": true, "for": true,
	"func": true, "go": true, "goto": true, "if": true, "import": true,
	"interface": true, "map": true, "package": true, "range": true, "return": true,
	"select": true, "struct": true, "switch": true, "type": true, "var": true,
}

var goTypes = map[string]bool{
	"any": true, "bool": true, "byte": true, "comparable": true,
	"complex64": true, "complex128": true, "error": true,
	"float32": true, "float64": true, "int": true, "int8": true,
	"int16": true, "int32": true, "int64": true, "rune": true,
	"string": true, "uint": true, "uint8": true, "uint16": true,
	"uint32": true, "uint64": true, "uintptr": true,
}

var goLiterals = map[string]bool{
	"true": true, "false": true, "nil": true, "iota": true,
}

var goBuiltins = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true, "complex": true,
	"copy": true, "delete": true, "imag": true, "len": true, "make": true,
	"max": true, "min": true, "new": true, "panic": true, "print": true,
	"println": true, "real": true, "recover": true,
}

func tokenizeGo(src string) []CodeToken {
	var tokens []CodeToken
	n := len(src)
	i := 0

	for i < n {
		ch := src[i]

		if ch == '/' && i+1 < n {
			if src[i+1] == '/' {
				end := scanLineToEnd(src, i)
				tokens = append(tokens, CodeToken{Kind: "cmt", Text: src[i:end]})
				i = end
				continue
			}
			if src[i+1] == '*' {
				end := scanBlockComment(src, i)
				tokens = append(tokens, CodeToken{Kind: "cmt", Text: src[i:end]})
				i = end
				continue
			}
		}

		if ch == '`' {
			end := i + 1
			for end < n && src[end] != '`' {
				end++
			}
			if end < n {
				end++
			}
			tokens = append(tokens, CodeToken{Kind: "str", Text: src[i:end]})
			i = end
			continue
		}

		if ch == '"' || ch == '\'' {
			end := scanQuotedString(src, i, ch, false)
			tokens = append(tokens, CodeToken{Kind: "str", Text: src[i:end]})
			i = end
			continue
		}

		if ch >= '0' && ch <= '9' {
			end := scanNumberLiteral(src, i, false)
			tokens = append(tokens, CodeToken{Kind: "num", Text: src[i:end]})
			i = end
			continue
		}

		r, size := utf8.DecodeRuneInString(src[i:])
		if isIdentStart(r) {
			end := i + size
			for end < n {
				nr, ns := utf8.DecodeRuneInString(src[end:])
				if !isIdentPart(nr) {
					break
				}
				end += ns
			}
			word := src[i:end]
			kind := ""
			switch {
			case goKeywords[word]:
				kind = "kw"
			case goTypes[word]:
				kind = "type"
			case goLiterals[word]:
				kind = "lit"
			case goBuiltins[word]:
				kind = "fn"
			case isFollowedByCallParen(src, end):
				kind = "fn"
			}
			tokens = append(tokens, CodeToken{Kind: kind, Text: word})
			i = end
			continue
		}

		if isOperatorChar(ch) {
			tokens = append(tokens, CodeToken{Kind: "op", Text: src[i : i+1]})
			i++
			continue
		}

		tokens = append(tokens, CodeToken{Text: src[i : i+size]})
		i += size
	}

	return tokens
}

var csKeywords = map[string]bool{
	"abstract": true, "add": true, "alias": true, "and": true, "as": true,
	"ascending": true, "async": true, "await": true, "base": true, "break": true,
	"by": true, "case": true, "catch": true, "checked": true, "class": true,
	"const": true, "continue": true, "default": true, "delegate": true, "descending": true,
	"do": true, "else": true, "enum": true, "equals": true, "event": true,
	"explicit": true, "extern": true, "file": true, "finally": true, "fixed": true,
	"for": true, "foreach": true, "from": true, "get": true, "global": true,
	"goto": true, "group": true, "if": true, "implicit": true, "in": true,
	"init": true, "interface": true, "internal": true, "into": true, "is": true,
	"join": true, "let": true, "lock": true, "managed": true, "nameof": true,
	"namespace": true, "new": true, "not": true, "notnull": true, "on": true,
	"operator": true, "or": true, "orderby": true, "out": true, "override": true,
	"params": true, "partial": true, "private": true, "protected": true, "public": true,
	"readonly": true, "record": true, "ref": true, "remove": true, "required": true,
	"return": true, "scoped": true, "sealed": true, "select": true, "set": true,
	"sizeof": true, "stackalloc": true, "static": true, "struct": true, "switch": true,
	"this": true, "throw": true, "try": true, "typeof": true, "unchecked": true,
	"unmanaged": true, "unsafe": true, "using": true, "value": true, "var": true,
	"virtual": true, "volatile": true, "when": true, "where": true, "while": true,
	"with": true, "yield": true,
}

var csTypes = map[string]bool{
	"bool": true, "byte": true, "char": true, "decimal": true, "double": true,
	"dynamic": true, "float": true, "int": true, "long": true, "nint": true,
	"nuint": true, "object": true, "sbyte": true, "short": true, "string": true,
	"uint": true, "ulong": true, "ushort": true, "void": true,
	"Action": true, "Console": true, "DateTime": true, "Dictionary": true,
	"Exception": true, "Func": true, "Guid": true, "IEnumerable": true,
	"IList": true, "List": true, "Math": true, "Memory": true,
	"Span": true, "String": true, "StringBuilder": true, "Task": true,
}

var csLiterals = map[string]bool{
	"true": true, "false": true, "null": true,
}

func scanCSVerbatimString(src string, quotePos int) int {
	n := len(src)
	i := quotePos + 1
	for i < n {
		if src[i] == '"' {
			if i+1 < n && src[i+1] == '"' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

func tokenizeCS(src string) []CodeToken {
	var tokens []CodeToken
	n := len(src)
	i := 0
	lineStart := true

	for i < n {
		ch := src[i]

		if ch == '\n' {
			tokens = append(tokens, CodeToken{Text: "\n"})
			lineStart = true
			i++
			continue
		}
		if ch == ' ' || ch == '\t' {
			tokens = append(tokens, CodeToken{Text: src[i : i+1]})
			i++
			continue
		}

		if ch == '#' && lineStart {
			end := scanLineToEnd(src, i)
			tokens = append(tokens, CodeToken{Kind: "pre", Text: src[i:end]})
			lineStart = false
			i = end
			continue
		}
		lineStart = false

		if ch == '/' && i+1 < n {
			if src[i+1] == '/' {
				end := scanLineToEnd(src, i)
				tokens = append(tokens, CodeToken{Kind: "cmt", Text: src[i:end]})
				i = end
				continue
			}
			if src[i+1] == '*' {
				end := scanBlockComment(src, i)
				tokens = append(tokens, CodeToken{Kind: "cmt", Text: src[i:end]})
				i = end
				continue
			}
		}

		if i+2 < n && ((src[i] == '$' && src[i+1] == '@' && src[i+2] == '"') || (src[i] == '@' && src[i+1] == '$' && src[i+2] == '"')) {
			end := scanCSVerbatimString(src, i+2)
			tokens = append(tokens, CodeToken{Kind: "str", Text: src[i:end]})
			i = end
			continue
		}
		if ch == '@' && i+1 < n && src[i+1] == '"' {
			end := scanCSVerbatimString(src, i+1)
			tokens = append(tokens, CodeToken{Kind: "str", Text: src[i:end]})
			i = end
			continue
		}
		if ch == '$' && i+1 < n && src[i+1] == '"' {
			end := scanQuotedString(src, i+1, '"', false)
			tokens = append(tokens, CodeToken{Kind: "str", Text: src[i:end]})
			i = end
			continue
		}

		if ch == '@' && i+1 < n {
			nr, ns := utf8.DecodeRuneInString(src[i+1:])
			if isIdentStart(nr) {
				end := i + 1 + ns
				for end < n {
					r2, s2 := utf8.DecodeRuneInString(src[end:])
					if !isIdentPart(r2) {
						break
					}
					end += s2
				}
				tokens = append(tokens, CodeToken{Text: src[i:end]})
				i = end
				continue
			}
		}

		if ch == '"' || ch == '\'' {
			end := scanQuotedString(src, i, ch, false)
			tokens = append(tokens, CodeToken{Kind: "str", Text: src[i:end]})
			i = end
			continue
		}

		if ch >= '0' && ch <= '9' {
			end := scanNumberLiteral(src, i, false)
			tokens = append(tokens, CodeToken{Kind: "num", Text: src[i:end]})
			i = end
			continue
		}

		r, size := utf8.DecodeRuneInString(src[i:])
		if isIdentStart(r) {
			end := i + size
			for end < n {
				nr, ns := utf8.DecodeRuneInString(src[end:])
				if !isIdentPart(nr) {
					break
				}
				end += ns
			}
			word := src[i:end]
			kind := ""
			switch {
			case csKeywords[word]:
				kind = "kw"
			case csTypes[word]:
				kind = "type"
			case csLiterals[word]:
				kind = "lit"
			case isFollowedByCallParen(src, end):
				kind = "fn"
			}
			tokens = append(tokens, CodeToken{Kind: kind, Text: word})
			i = end
			continue
		}

		if isOperatorChar(ch) {
			tokens = append(tokens, CodeToken{Kind: "op", Text: src[i : i+1]})
			i++
			continue
		}

		tokens = append(tokens, CodeToken{Text: src[i : i+size]})
		i += size
	}

	return tokens
}

var jsKeywords = map[string]bool{
	"as": true, "async": true, "await": true, "break": true, "case": true,
	"catch": true, "class": true, "const": true, "continue": true, "debugger": true,
	"default": true, "delete": true, "do": true, "else": true, "export": true,
	"extends": true, "finally": true, "for": true, "from": true, "function": true,
	"get": true, "if": true, "import": true, "in": true, "instanceof": true,
	"let": true, "new": true, "of": true, "return": true, "set": true,
	"static": true, "super": true, "switch": true, "this": true, "throw": true,
	"try": true, "typeof": true, "var": true, "void": true, "while": true,
	"with": true, "yield": true,
}

var jsBuiltins = map[string]bool{
	"Array": true, "BigInt": true, "Boolean": true, "Date": true, "Error": true,
	"FormData": true, "JSON": true, "Map": true, "Math": true, "Number": true,
	"Object": true, "Promise": true, "RegExp": true, "Set": true, "String": true,
	"Symbol": true, "URL": true, "XMLHttpRequest": true, "console": true,
	"document": true, "exports": true, "fetch": true, "globalThis": true,
	"module": true, "navigator": true, "process": true, "require": true,
	"setInterval": true, "setTimeout": true, "window": true,
}

var jsLiterals = map[string]bool{
	"true": true, "false": true, "null": true, "undefined": true,
	"NaN": true, "Infinity": true,
}

var jsRegexBeforeKeywords = map[string]bool{
	"return": true, "throw": true, "case": true, "in": true, "of": true,
	"typeof": true, "void": true, "delete": true, "await": true, "yield": true,
	"else": true, "do": true, "new": true,
}

func scanJSRegex(src string, start int) (int, bool) {
	n := len(src)
	i := start + 1
	inClass := false
	for i < n {
		ch := src[i]
		if ch == '\n' {
			return start, false
		}
		if ch == '\\' {
			if i+1 < n && src[i+1] != '\n' {
				i += 2
				continue
			}
			return start, false
		}
		if ch == '[' {
			inClass = true
			i++
			continue
		}
		if ch == ']' && inClass {
			inClass = false
			i++
			continue
		}
		if ch == '/' && !inClass {
			i++
			for i < n && ((src[i] >= 'a' && src[i] <= 'z') || (src[i] >= 'A' && src[i] <= 'Z')) {
				i++
			}
			return i, true
		}
		i++
	}
	return start, false
}

func tokenizeJS(src string, depth int) []CodeToken {
	var tokens []CodeToken
	n := len(src)
	i := 0
	canStartRegex := true

	for i < n {
		ch := src[i]

		if ch == ' ' || ch == '\t' || ch == '\n' {
			tokens = append(tokens, CodeToken{Text: src[i : i+1]})
			i++
			continue
		}

		if ch == '/' {
			if i+1 < n && src[i+1] == '/' {
				end := scanLineToEnd(src, i)
				tokens = append(tokens, CodeToken{Kind: "cmt", Text: src[i:end]})
				i = end
				continue
			}
			if i+1 < n && src[i+1] == '*' {
				end := scanBlockComment(src, i)
				tokens = append(tokens, CodeToken{Kind: "cmt", Text: src[i:end]})
				i = end
				continue
			}
			if canStartRegex {
				if end, ok := scanJSRegex(src, i); ok {
					tokens = append(tokens, CodeToken{Kind: "str", Text: src[i:end]})
					canStartRegex = false
					i = end
					continue
				}
			}
			tokens = append(tokens, CodeToken{Kind: "op", Text: "/"})
			canStartRegex = true
			i++
			continue
		}

		if ch == '`' {
			end, tplTokens := scanJSTemplateLiteral(src, i, depth)
			tokens = append(tokens, tplTokens...)
			canStartRegex = false
			i = end
			continue
		}

		if ch == '"' || ch == '\'' {
			end := scanQuotedString(src, i, ch, false)
			tokens = append(tokens, CodeToken{Kind: "str", Text: src[i:end]})
			canStartRegex = false
			i = end
			continue
		}

		if ch >= '0' && ch <= '9' {
			end := scanNumberLiteral(src, i, true)
			tokens = append(tokens, CodeToken{Kind: "num", Text: src[i:end]})
			canStartRegex = false
			i = end
			continue
		}

		r, size := utf8.DecodeRuneInString(src[i:])
		if isJSIdentStart(r) {
			end := i + size
			for end < n {
				nr, ns := utf8.DecodeRuneInString(src[end:])
				if !isJSIdentPart(nr) {
					break
				}
				end += ns
			}
			word := src[i:end]
			kind := ""
			switch {
			case jsKeywords[word]:
				kind = "kw"
			case jsLiterals[word]:
				kind = "lit"
			case jsBuiltins[word]:
				kind = "type"
			case isFollowedByCallParen(src, end):
				kind = "fn"
			}
			tokens = append(tokens, CodeToken{Kind: kind, Text: word})
			canStartRegex = jsRegexBeforeKeywords[word]
			i = end
			continue
		}

		if isOperatorChar(ch) {
			tokens = append(tokens, CodeToken{Kind: "op", Text: src[i : i+1]})
			canStartRegex = ch != '.'
			i++
			continue
		}

		tokens = append(tokens, CodeToken{Text: src[i : i+size]})
		switch ch {
		case '(', '[', '{', ',', ';':
			canStartRegex = true
		case ')', ']', '}':
			canStartRegex = false
		}
		i += size
	}

	return tokens
}

func scanJSTemplateLiteral(src string, start int, depth int) (int, []CodeToken) {
	var tokens []CodeToken
	n := len(src)
	segStart := start
	i := start + 1

	for i < n {
		ch := src[i]
		if ch == '\\' {
			if i+1 < n {
				i += 2
				continue
			}
			i = n
			break
		}
		if ch == '`' {
			tokens = append(tokens, CodeToken{Kind: "str", Text: src[segStart : i+1]})
			return i + 1, tokens
		}
		if ch == '$' && i+1 < n && src[i+1] == '{' && depth < 8 {
			if i > segStart {
				tokens = append(tokens, CodeToken{Kind: "str", Text: src[segStart:i]})
			}
			tokens = append(tokens, CodeToken{Kind: "op", Text: "${"})
			exprStart := i + 2
			exprEnd := findMatchingBraceJS(src, exprStart)
			if exprEnd < n && src[exprEnd] == '}' {
				tokens = append(tokens, tokenizeJS(src[exprStart:exprEnd], depth+1)...)
				tokens = append(tokens, CodeToken{Kind: "op", Text: "}"})
				i = exprEnd + 1
				segStart = i
				continue
			}
			tokens = append(tokens, tokenizeJS(src[exprStart:n], depth+1)...)
			return n, tokens
		}
		i++
	}

	if n > segStart {
		tokens = append(tokens, CodeToken{Kind: "str", Text: src[segStart:n]})
	}
	return n, tokens
}

func findMatchingBraceJS(src string, start int) int {
	n := len(src)
	i := start
	braceDepth := 1
	for i < n {
		ch := src[i]
		if ch == '/' && i+1 < n {
			if src[i+1] == '/' {
				i = scanLineToEnd(src, i)
				continue
			}
			if src[i+1] == '*' {
				i = scanBlockComment(src, i)
				continue
			}
		}
		if ch == '"' || ch == '\'' {
			i = scanQuotedString(src, i, ch, false)
			continue
		}
		if ch == '`' {
			i = scanQuotedString(src, i, '`', true)
			continue
		}
		if ch == '{' {
			braceDepth++
		} else if ch == '}' {
			braceDepth--
			if braceDepth == 0 {
				return i
			}
		}
		i++
	}
	return n
}
