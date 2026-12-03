package sql

import "fmt"

type Parser struct {
	toks []Token
	pos  int
}

// Parse parses exactly one statement (an optional trailing `;` is allowed
// and consumed; anything after that is an error — v0.3 does not support
// multiple statements in one call).
func Parse(src string) (Statement, error) {
	toks, err := Tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &Parser{toks: toks}
	stmt, err := p.parseStatement()
	if err != nil {
		return nil, err
	}
	if p.cur().Kind == TokSemicolon {
		p.pos++
	}
	if p.cur().Kind != TokEOF {
		return nil, fmt.Errorf("unexpected trailing input at position %d", p.cur().Pos)
	}
	return stmt, nil
}

func (p *Parser) cur() Token { return p.toks[p.pos] }
func (p *Parser) advance()   { p.pos++ }

func (p *Parser) expectKeyword(kw string) error {
	if p.cur().Kind != TokKeyword || p.cur().Text != kw {
		return fmt.Errorf("expected %s at position %d, got %q", kw, p.cur().Pos, p.cur().Text)
	}
	p.advance()
	return nil
}

func (p *Parser) expectIdent() (string, error) {
	if p.cur().Kind != TokIdent {
		return "", fmt.Errorf("expected identifier at position %d, got %q", p.cur().Pos, p.cur().Text)
	}
	name := p.cur().Text
	p.advance()
	return name, nil
}

func (p *Parser) expectKind(k TokenKind, what string) error {
	if p.cur().Kind != k {
		return fmt.Errorf("expected %s at position %d, got %q", what, p.cur().Pos, p.cur().Text)
	}
	p.advance()
	return nil
}

func (p *Parser) parseStatement() (Statement, error) {
	if p.cur().Kind != TokKeyword {
		return nil, fmt.Errorf("expected a statement keyword at position %d, got %q", p.cur().Pos, p.cur().Text)
	}
	switch p.cur().Text {
	case "CREATE":
		return p.parseCreate()
	case "USE":
		return p.parseUse()
	case "INSERT":
		return p.parseInsert()
	case "SELECT":
		return p.parseSelect()
	case "SHOW":
		return p.parseShowVersion()
	case "BEGIN":
		p.advance()
		return BeginStmt{}, nil
	case "COMMIT":
		p.advance()
		return CommitStmt{}, nil
	case "ROLLBACK":
		p.advance()
		return RollbackStmt{}, nil
	default:
		return nil, fmt.Errorf("unsupported statement %q at position %d", p.cur().Text, p.cur().Pos)
	}
}

func (p *Parser) parseShowVersion() (Statement, error) {
	if err := p.expectKeyword("SHOW"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("VERSION"); err != nil {
		return nil, err
	}
	return ShowVersionStmt{}, nil
}

// parseCreate looks one token past CREATE to decide which of
// CREATE DATABASE / CREATE TABLE / CREATE TRIGGER is being parsed.
func (p *Parser) parseCreate() (Statement, error) {
	if p.pos+1 >= len(p.toks) {
		return nil, fmt.Errorf("expected DATABASE, TABLE or TRIGGER after CREATE at position %d", p.cur().Pos)
	}
	switch p.toks[p.pos+1].Text {
	case "DATABASE":
		return p.parseCreateDatabase()
	case "TABLE":
		return p.parseCreateTable()
	case "TRIGGER":
		return p.parseCreateTrigger()
	default:
		return nil, fmt.Errorf("expected DATABASE, TABLE or TRIGGER after CREATE at position %d, got %q", p.toks[p.pos+1].Pos, p.toks[p.pos+1].Text)
	}
}

func (p *Parser) parseCreateDatabase() (Statement, error) {
	if err := p.expectKeyword("CREATE"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("DATABASE"); err != nil {
		return nil, err
	}
	name, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	return CreateDatabaseStmt{Name: name}, nil
}

func (p *Parser) parseUse() (Statement, error) {
	if err := p.expectKeyword("USE"); err != nil {
		return nil, err
	}
	name, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	return UseStmt{Database: name}, nil
}

// parseCreateTrigger parses:
//
//	CREATE TRIGGER <name> AFTER INSERT ON <table>
//	INSERT INTO <actionTable> VALUES (<value-or-NEW.col>, ...)
func (p *Parser) parseCreateTrigger() (Statement, error) {
	if err := p.expectKeyword("CREATE"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("TRIGGER"); err != nil {
		return nil, err
	}
	name, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	if err := p.expectKeyword("AFTER"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("INSERT"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("ON"); err != nil {
		return nil, err
	}
	table, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	if err := p.expectKeyword("INSERT"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("INTO"); err != nil {
		return nil, err
	}
	actionTable, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	if err := p.expectKeyword("VALUES"); err != nil {
		return nil, err
	}
	if err := p.expectKind(TokLParen, "'('"); err != nil {
		return nil, err
	}

	var values []TriggerValue
	for {
		v, err := p.parseTriggerValue()
		if err != nil {
			return nil, err
		}
		values = append(values, v)
		if p.cur().Kind == TokComma {
			p.advance()
			continue
		}
		break
	}
	if err := p.expectKind(TokRParen, "')'"); err != nil {
		return nil, err
	}

	return CreateTriggerStmt{Trigger{
		Name:         name,
		Table:        table,
		ActionTable:  actionTable,
		ActionValues: values,
	}}, nil
}

// parseTriggerValue parses either a literal (same as a normal INSERT value)
// or NEW.<column>.
func (p *Parser) parseTriggerValue() (TriggerValue, error) {
	if p.cur().Kind == TokKeyword && p.cur().Text == "NEW" {
		p.advance()
		if err := p.expectKind(TokDot, "'.'"); err != nil {
			return TriggerValue{}, err
		}
		col, err := p.expectIdent()
		if err != nil {
			return TriggerValue{}, err
		}
		return TriggerValue{IsNewRef: true, Column: col}, nil
	}
	v, err := p.parseValue()
	if err != nil {
		return TriggerValue{}, err
	}
	return TriggerValue{Literal: v}, nil
}

func (p *Parser) parseCreateTable() (Statement, error) {
	if err := p.expectKeyword("CREATE"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("TABLE"); err != nil {
		return nil, err
	}
	table, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	if err := p.expectKind(TokLParen, "'('"); err != nil {
		return nil, err
	}

	var cols []ColumnDef
	for {
		name, err := p.expectIdent()
		if err != nil {
			return nil, err
		}
		if p.cur().Kind != TokKeyword || (p.cur().Text != "INTEGER" && p.cur().Text != "TEXT") {
			return nil, fmt.Errorf("expected column type (INTEGER or TEXT) at position %d, got %q", p.cur().Pos, p.cur().Text)
		}
		colType := ColInteger
		if p.cur().Text == "TEXT" {
			colType = ColText
		}
		p.advance()
		cols = append(cols, ColumnDef{Name: name, Type: colType})

		if p.cur().Kind == TokComma {
			p.advance()
			continue
		}
		break
	}
	if err := p.expectKind(TokRParen, "')'"); err != nil {
		return nil, err
	}
	if len(cols) == 0 {
		return nil, fmt.Errorf("CREATE TABLE needs at least one column (the first is the primary key)")
	}
	if cols[0].Type != ColInteger {
		return nil, fmt.Errorf("the first column (%s) is the primary key and must be INTEGER (v0.3 rule: no auto-increment yet)", cols[0].Name)
	}
	return CreateTableStmt{Table: table, Columns: cols}, nil
}

func (p *Parser) parseInsert() (Statement, error) {
	if err := p.expectKeyword("INSERT"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("INTO"); err != nil {
		return nil, err
	}
	table, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	if err := p.expectKeyword("VALUES"); err != nil {
		return nil, err
	}
	if err := p.expectKind(TokLParen, "'('"); err != nil {
		return nil, err
	}

	var values []Value
	for {
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		values = append(values, v)
		if p.cur().Kind == TokComma {
			p.advance()
			continue
		}
		break
	}
	if err := p.expectKind(TokRParen, "')'"); err != nil {
		return nil, err
	}
	return InsertStmt{Table: table, Values: values}, nil
}

func (p *Parser) parseSelect() (Statement, error) {
	if err := p.expectKeyword("SELECT"); err != nil {
		return nil, err
	}
	if err := p.expectKind(TokStar, "'*' (v0.3 only supports SELECT *)"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("FROM"); err != nil {
		return nil, err
	}
	table, err := p.expectIdent()
	if err != nil {
		return nil, err
	}

	var asOfVersion *int64
	if p.cur().Kind == TokKeyword && p.cur().Text == "AS" {
		p.advance()
		if err := p.expectKeyword("OF"); err != nil {
			return nil, err
		}
		if err := p.expectKeyword("VERSION"); err != nil {
			return nil, err
		}
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		if !v.IsInt {
			return nil, fmt.Errorf("AS OF VERSION expects an integer, got a string at position %d", p.cur().Pos)
		}
		asOfVersion = &v.Int
	}

	var where *WhereClause
	if p.cur().Kind == TokKeyword && p.cur().Text == "WHERE" {
		p.advance()
		col, err := p.expectIdent()
		if err != nil {
			return nil, err
		}
		if err := p.expectKind(TokEquals, "'='"); err != nil {
			return nil, err
		}
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		where = &WhereClause{Column: col, Value: v}
	}

	return SelectStmt{Table: table, Where: where, AsOfVersion: asOfVersion}, nil
}

func (p *Parser) parseValue() (Value, error) {
	switch p.cur().Kind {
	case TokInt:
		var n int64
		for _, c := range p.cur().Text {
			n = n*10 + int64(c-'0')
		}
		p.advance()
		return Value{IsInt: true, Int: n}, nil
	case TokString:
		s := p.cur().Text
		p.advance()
		return Value{IsInt: false, Str: s}, nil
	default:
		return Value{}, fmt.Errorf("expected a literal value at position %d, got %q", p.cur().Pos, p.cur().Text)
	}
}
