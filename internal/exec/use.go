package exec

import (
	"strings"
	"unicode"

	"dbcc/internal/sqltext"
)

// useDialects have a USE statement; on others (PostgreSQL) "use" is an
// ordinary name and nothing is tracked.
var useDialects = map[string]bool{"mysql": true, "mariadb": true, "mssql": true}

// LastUse returns the database a statement switches to with USE (A32).
//
// batch false (MySQL, MariaDB: statements are split): only a statement
// that starts with USE counts — "USE shop", "use `my db`;" after
// comments. batch true (MSSQL: a GO batch holds several statements): the
// last USE of the batch, read with the dialect's tokenizer so strings and
// comments do not count; USE after "(", "," or "." and the hints
// USE INDEX/KEY/HINT/PLAN are not a USE. ok is false for no USE. Both
// paths test the text cheaply before tokenizing (source runs GB dumps).
func LastUse(t sqltext.Tokenizer, stmt string, batch bool) (db string, ok bool) {
	if !batch {
		s := skipSpaceAndComments(stmt)
		if len(s) < 4 || !strings.EqualFold(s[:3], "use") || isWordByte(s[3]) {
			return "", false
		}
		stmt = s // short: the USE statement itself
	} else if !hasUseWord(stmt) {
		return "", false
	}
	var toks []sqltext.Token
	for _, tok := range t.Tokenize(stmt) {
		if tok.Kind != sqltext.TokWhitespace && tok.Kind != sqltext.TokComment {
			toks = append(toks, tok)
		}
	}
	for i := 0; i+1 < len(toks); i++ {
		if toks[i].Kind != sqltext.TokIdent || !strings.EqualFold(toks[i].Text, "USE") {
			continue
		}
		if !batch && i > 0 {
			break
		}
		if i > 0 && toks[i-1].Kind == sqltext.TokPunct && strings.ContainsAny(toks[i-1].Text, "(,.") {
			continue // OPTION (USE HINT …), a list, a qualified name
		}
		next := toks[i+1]
		switch next.Kind {
		case sqltext.TokIdent:
			switch strings.ToUpper(next.Text) {
			case "INDEX", "KEY", "HINT", "PLAN":
				continue
			}
			db, ok = next.Text, true
		case sqltext.TokQuotedIdent:
			db, ok = unquoteIdent(next.Text), true
		}
	}
	return db, ok
}

// UsesUSE reports whether a dialect (by name) has a USE statement, and
// whether its statements are batches (MSSQL).
func UsesUSE(dialect string) (has, batch bool) {
	return useDialects[dialect], dialect == "mssql"
}

// unquoteIdent removes `…`, "…" or […] and undoubles the closing quote.
func unquoteIdent(s string) string {
	if len(s) < 2 {
		return s
	}
	closing := s[len(s)-1:]
	return strings.ReplaceAll(s[1:len(s)-1], closing+closing, closing)
}

// hasUseWord reports "use" as a whole word, in any case, without
// allocating ("user_id", "house" do not count).
func hasUseWord(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if s[i]|0x20 == 'u' && s[i+1]|0x20 == 's' && s[i+2]|0x20 == 'e' &&
			(i == 0 || !isWordByte(s[i-1])) && (i+3 == len(s) || !isWordByte(s[i+3])) {
			return true
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return b == '_' || b == '$' || b == '@' || b == '#' || b >= 0x80 || unicode.IsLetter(rune(b)) || unicode.IsDigit(rune(b))
}

// skipSpaceAndComments drops leading white space, -- and # line comments
// and /* */ block comments.
func skipSpaceAndComments(s string) string {
	for {
		s = strings.TrimLeftFunc(s, unicode.IsSpace)
		switch {
		case strings.HasPrefix(s, "--"), strings.HasPrefix(s, "#"):
			i := strings.IndexByte(s, '\n')
			if i < 0 {
				return ""
			}
			s = s[i+1:]
		case strings.HasPrefix(s, "/*") && !strings.HasPrefix(s, "/*!"):
			i := strings.Index(s[2:], "*/")
			if i < 0 {
				return ""
			}
			s = s[2+i+2:]
		default:
			return s
		}
	}
}
