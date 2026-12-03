// Package sql is a small SQL subset: CREATE DATABASE, USE, CREATE TABLE,
// INSERT, SELECT ... WHERE col = value (equality only), and
// CREATE TRIGGER ... AFTER INSERT ON ... (anything richer than this is real
// future work, not secretly supported). This file is the lexer.
package sql

import (
	"fmt"
	"strings"
)

type TokenKind int

const (
	TokEOF TokenKind = iota
	TokIdent
	TokKeyword
	TokInt
	TokString
	TokLParen
	TokRParen
	TokComma
	TokStar
	TokEquals
	TokSemicolon
	TokDot
)

type Token struct {
	Kind TokenKind
	Text string // for Ident/Keyword: the identifier text; for Int: the digits; for String: the unquoted content
	Pos  int    // byte offset in the source, for error messages
}

var keywords = map[string]bool{
	"CREATE": true, "TABLE": true, "INSERT": true, "INTO": true, "VALUES": true,
	"SELECT": true, "FROM": true, "WHERE": true, "INTEGER": true, "TEXT": true,
	"DATABASE": true, "USE": true,
	"TRIGGER": true, "AFTER": true, "ON": true, "NEW": true,
	"AS": true, "OF": true, "VERSION": true, "SHOW": true,
	"BEGIN": true, "COMMIT": true, "ROLLBACK": true,
}

type Lexer struct {
	src []rune
	pos int
}

func NewLexer(src string) *Lexer {
	return &Lexer{src: []rune(src)}
}

func (l *Lexer) peekByte() rune {
	if l.pos >= len(l.src) {
		return 0
	}
	return l.src[l.pos]
}

func (l *Lexer) Next() (Token, error) {
	l.skipSpace()
	start := l.pos
	if l.pos >= len(l.src) {
		return Token{Kind: TokEOF, Pos: start}, nil
	}
	c := l.src[l.pos]

	switch {
	case c == '(':
		l.pos++
		return Token{Kind: TokLParen, Pos: start}, nil
	case c == ')':
		l.pos++
		return Token{Kind: TokRParen, Pos: start}, nil
	case c == ',':
		l.pos++
		return Token{Kind: TokComma, Pos: start}, nil
	case c == '*':
		l.pos++
		return Token{Kind: TokStar, Pos: start}, nil
	case c == '=':
		l.pos++
		return Token{Kind: TokEquals, Pos: start}, nil
	case c == ';':
		l.pos++
		return Token{Kind: TokSemicolon, Pos: start}, nil
	case c == '.':
		l.pos++
		return Token{Kind: TokDot, Pos: start}, nil
	case c == '\'':
		return l.lexString(start)
	case isDigit(c):
		return l.lexInt(start)
	case isIdentStart(c):
		return l.lexIdentOrKeyword(start)
	default:
		return Token{}, fmt.Errorf("unexpected character %q at position %d", c, start)
	}
}

func (l *Lexer) skipSpace() {
	for l.pos < len(l.src) {
		switch l.src[l.pos] {
		case ' ', '\t', '\n', '\r':
			l.pos++
		default:
			return
		}
	}
}

func (l *Lexer) lexString(start int) (Token, error) {
	l.pos++ // consume opening quote
	var sb strings.Builder
	for {
		if l.pos >= len(l.src) {
			return Token{}, fmt.Errorf("unterminated string literal starting at position %d", start)
		}
		c := l.src[l.pos]
		if c == '\'' {
			// support '' as an escaped single quote inside the literal
			if l.pos+1 < len(l.src) && l.src[l.pos+1] == '\'' {
				sb.WriteRune('\'')
				l.pos += 2
				continue
			}
			l.pos++
			return Token{Kind: TokString, Text: sb.String(), Pos: start}, nil
		}
		sb.WriteRune(c)
		l.pos++
	}
}

func (l *Lexer) lexInt(start int) (Token, error) {
	var sb strings.Builder
	for l.pos < len(l.src) && isDigit(l.src[l.pos]) {
		sb.WriteRune(l.src[l.pos])
		l.pos++
	}
	return Token{Kind: TokInt, Text: sb.String(), Pos: start}, nil
}

func (l *Lexer) lexIdentOrKeyword(start int) (Token, error) {
	var sb strings.Builder
	for l.pos < len(l.src) && isIdentPart(l.src[l.pos]) {
		sb.WriteRune(l.src[l.pos])
		l.pos++
	}
	text := sb.String()
	upper := strings.ToUpper(text)
	if keywords[upper] {
		return Token{Kind: TokKeyword, Text: upper, Pos: start}, nil
	}
	return Token{Kind: TokIdent, Text: text, Pos: start}, nil
}

func isDigit(c rune) bool      { return c >= '0' && c <= '9' }
func isIdentStart(c rune) bool { return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isIdentPart(c rune) bool  { return isIdentStart(c) || isDigit(c) }

// Tokenize runs the lexer to completion, returning every token including a
// trailing TokEOF. Convenient for parser tests and for the parser itself
// (which just walks this slice with an index rather than re-calling Next).
func Tokenize(src string) ([]Token, error) {
	l := NewLexer(src)
	var toks []Token
	for {
		t, err := l.Next()
		if err != nil {
			return nil, err
		}
		toks = append(toks, t)
		if t.Kind == TokEOF {
			return toks, nil
		}
	}
}
