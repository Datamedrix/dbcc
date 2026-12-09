package sqltext

import "strings"

// SimpleSelectTable recognises a simple single-table query (A33):
//
//	SELECT [TOP n | TOP (n) [PERCENT]] <* | column list> FROM <table> [[AS] alias]
//	       [WHERE …] [ORDER BY …] [LIMIT …] [OFFSET …] [FETCH …]
//
// The column list holds plain or quoted column names, optionally qualified
// by the table name or the alias (f.id, foo.*), without aliases,
// expressions, functions or literals. The table name has one to three
// parts, quoted or bare. Joins, comma joins, subqueries in the select list
// or FROM, DISTINCT, GROUP BY, HAVING, set operations, CTEs, INTO and
// locking clauses (FOR …) are rejected; parentheses after the WHERE /
// ORDER BY / … start are fine as long as no set operation or grouping
// appears at the top level. It returns the unquoted name parts of the
// table, or false.
func SimpleSelectTable(t Tokenizer, stmt string) ([]string, bool) {
	var sig []Token
	for _, tok := range t.Tokenize(stmt) {
		switch tok.Kind {
		case TokWhitespace, TokComment, TokEOF:
			continue
		case TokExecComment:
			return nil, false // MySQL /*! … */ is code we do not understand
		}
		sig = append(sig, tok)
	}
	// Trailing statement delimiters.
	for len(sig) > 0 {
		last := sig[len(sig)-1]
		if last.Kind == TokDelimiter || isPunct(last, ";") {
			sig = sig[:len(sig)-1]
			continue
		}
		break
	}
	p := &simpleParser{toks: sig}
	if !p.keyword("SELECT") {
		return nil, false
	}
	p.top()
	// Select list.
	type colRef struct{ qual []string }
	var refs []colRef
	for {
		if p.punct("*") {
			refs = append(refs, colRef{})
		} else {
			parts, star, ok := p.columnRef()
			if !ok {
				return nil, false
			}
			if len(parts) > 1 || star {
				q := parts
				if !star {
					q = parts[:len(parts)-1]
				}
				refs = append(refs, colRef{qual: q})
			}
		}
		if p.punct(",") {
			continue
		}
		break
	}
	if !p.keyword("FROM") {
		return nil, false
	}
	table, ok := p.name(3)
	if !ok {
		return nil, false
	}
	alias := ""
	if p.keyword("AS") {
		tok, ok := p.peek()
		if !ok || !isName(tok) {
			return nil, false
		}
		alias = nameOf(tok)
		p.i++
	} else if tok, ok := p.peek(); ok && isName(tok) && !(tok.Kind == TokIdent && simpleNoAlias[strings.ToUpper(tok.Text)]) {
		alias = nameOf(tok)
		p.i++
	}
	// Qualified columns must name the table or its alias.
	for _, r := range refs {
		if r.qual == nil {
			continue
		}
		if !qualifies(r.qual, table, alias) {
			return nil, false
		}
	}
	if p.done() {
		return table, true
	}
	tok, _ := p.peek()
	if tok.Kind != TokIdent || !simpleTail[strings.ToUpper(tok.Text)] {
		return nil, false
	}
	depth := 0
	for _, tok := range p.toks[p.i:] {
		switch {
		case isPunct(tok, "("):
			depth++
		case isPunct(tok, ")"):
			depth--
			if depth < 0 {
				return nil, false
			}
		case isPunct(tok, ";") || tok.Kind == TokDelimiter:
			return nil, false // a second statement
		case depth == 0 && tok.Kind == TokIdent && simpleTopReject[strings.ToUpper(tok.Text)]:
			return nil, false
		}
	}
	if depth != 0 {
		return nil, false
	}
	return table, true
}

// simpleTail are the clauses that may follow FROM table [alias].
var simpleTail = map[string]bool{"WHERE": true, "ORDER": true, "LIMIT": true, "OFFSET": true, "FETCH": true}

// simpleTopReject are words that make a query non-simple when they appear
// outside parentheses after the table.
var simpleTopReject = map[string]bool{
	"UNION": true, "INTERSECT": true, "EXCEPT": true,
	"GROUP": true, "HAVING": true, "WINDOW": true, "INTO": true, "FOR": true, "JOIN": true,
}

// simpleNoAlias are keywords that cannot be a bare table alias.
var simpleNoAlias = map[string]bool{
	"WHERE": true, "ORDER": true, "LIMIT": true, "OFFSET": true, "FETCH": true,
	"GROUP": true, "HAVING": true, "WINDOW": true, "UNION": true, "INTERSECT": true,
	"EXCEPT": true, "INTO": true, "FOR": true, "LOCK": true,
	"JOIN": true, "INNER": true, "LEFT": true, "RIGHT": true, "FULL": true,
	"CROSS": true, "NATURAL": true, "OUTER": true, "STRAIGHT_JOIN": true,
	"ON": true, "USING": true, "WITH": true, "TABLESAMPLE": true, "PARTITION": true,
	"OPTION": true, "AS": true,
}

// simpleLiteral are bare words that are values, not columns.
var simpleLiteral = map[string]bool{
	"NULL": true, "TRUE": true, "FALSE": true, "DEFAULT": true, "DISTINCT": true, "ALL": true,
	"CURRENT_DATE": true, "CURRENT_TIME": true, "CURRENT_TIMESTAMP": true, "LOCALTIME": true,
	"LOCALTIMESTAMP": true, "CURRENT_USER": true, "SESSION_USER": true, "SYSTEM_USER": true,
	"USER": true, "CURRENT_SCHEMA": true, "CURRENT_CATALOG": true, "CURRENT_ROLE": true,
	"FROM": true, "SELECT": true, "CASE": true, "NOT": true, "EXISTS": true,
	"ONLY": true, "LATERAL": true,
}

// qualifies reports whether the qualifier of a column names the table
// (a suffix of its name parts) or its alias, ignoring case.
func qualifies(qual, table []string, alias string) bool {
	if alias != "" {
		// With an alias, the table must be referred to by the alias.
		return len(qual) == 1 && strings.EqualFold(qual[0], alias)
	}
	if len(qual) > len(table) {
		return false
	}
	off := len(table) - len(qual)
	for i, q := range qual {
		if !strings.EqualFold(q, table[off+i]) {
			return false
		}
	}
	return true
}

type simpleParser struct {
	toks []Token
	i    int
}

func (p *simpleParser) peek() (Token, bool) {
	if p.i >= len(p.toks) {
		return Token{}, false
	}
	return p.toks[p.i], true
}

func (p *simpleParser) done() bool { return p.i >= len(p.toks) }

func (p *simpleParser) keyword(w string) bool {
	if t, ok := p.peek(); ok && isKeyword(t, w) {
		p.i++
		return true
	}
	return false
}

func (p *simpleParser) punct(s string) bool {
	if t, ok := p.peek(); ok && isPunct(t, s) {
		p.i++
		return true
	}
	return false
}

// top skips MSSQL TOP n, TOP (n) and a following PERCENT. TOP followed by
// anything else is left alone (a column named top).
func (p *simpleParser) top() {
	t, ok := p.peek()
	if !ok || !isKeyword(t, "TOP") || p.i+1 >= len(p.toks) {
		return
	}
	n := p.toks[p.i+1]
	switch {
	case n.Kind == TokNumber:
		p.i += 2
	case isPunct(n, "(") && p.i+3 < len(p.toks) && p.toks[p.i+2].Kind == TokNumber && isPunct(p.toks[p.i+3], ")"):
		p.i += 4
	default:
		return
	}
	p.keyword("PERCENT")
}

// part reads one name part: a quoted identifier or a bare word that is
// not a value keyword.
func (p *simpleParser) part() (string, bool) {
	t, ok := p.peek()
	if !ok || !isName(t) {
		return "", false
	}
	if t.Kind == TokIdent && simpleLiteral[strings.ToUpper(t.Text)] {
		return "", false
	}
	p.i++
	return nameOf(t), true
}

// name reads a dotted name of at most max parts.
func (p *simpleParser) name(max int) ([]string, bool) {
	var parts []string
	for {
		s, ok := p.part()
		if !ok {
			return nil, false
		}
		parts = append(parts, s)
		if !p.punct(".") {
			break
		}
		if len(parts) >= max {
			return nil, false
		}
	}
	return parts, true
}

// columnRef reads col, q.col or q.* (q of up to three parts).
func (p *simpleParser) columnRef() (parts []string, star bool, ok bool) {
	for {
		s, ok := p.part()
		if !ok {
			return nil, false, false
		}
		parts = append(parts, s)
		if !p.punct(".") {
			return parts, false, true
		}
		if p.punct("*") {
			return parts, true, true
		}
		if len(parts) >= 4 {
			return nil, false, false
		}
	}
}
