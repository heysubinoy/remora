package pipeline

import (
	"fmt"
	"strings"
	"unicode"
)

// ConditionVars are the variables a job's `if:` can reference.
var ConditionVars = []string{"branch", "trigger", "sha", "pipeline"}

// Condition is a parsed `if:` expression. Grammar (deliberately tiny):
//
//	expr   := and ( "||" and )*
//	and    := cmp ( "&&" cmp )*
//	cmp    := "(" expr ")" | ident ( "==" | "!=" ) string
//
// e.g.  branch == "main" && trigger != "schedule"
type Condition struct{ root condNode }

type condNode interface {
	eval(vars map[string]string) bool
}

type orNode struct{ l, r condNode }
type andNode struct{ l, r condNode }
type cmpNode struct {
	ident, value string
	negate       bool
}

func (n orNode) eval(v map[string]string) bool  { return n.l.eval(v) || n.r.eval(v) }
func (n andNode) eval(v map[string]string) bool { return n.l.eval(v) && n.r.eval(v) }
func (n cmpNode) eval(v map[string]string) bool { return (v[n.ident] == n.value) != n.negate }

// Eval evaluates the condition. An empty condition is always true.
func (c *Condition) Eval(vars map[string]string) bool {
	if c == nil || c.root == nil {
		return true
	}
	return c.root.eval(vars)
}

// ParseCondition parses an `if:` expression.
func ParseCondition(src string) (*Condition, error) {
	if strings.TrimSpace(src) == "" {
		return &Condition{}, nil
	}
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &condParser{toks: toks}
	n, err := p.expr()
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.toks) {
		return nil, fmt.Errorf("`if`: unexpected %q", p.toks[p.pos].val)
	}
	return &Condition{root: n}, nil
}

type tokKind int

const (
	tIdent tokKind = iota
	tString
	tOp
	tLParen
	tRParen
)

type tok struct {
	kind tokKind
	val  string
}

func lex(s string) ([]tok, error) {
	var out []tok
	for i := 0; i < len(s); {
		c := rune(s[i])
		switch {
		case unicode.IsSpace(c):
			i++
		case c == '(':
			out = append(out, tok{tLParen, "("})
			i++
		case c == ')':
			out = append(out, tok{tRParen, ")"})
			i++
		case c == '"' || c == '\'':
			end := strings.IndexByte(s[i+1:], byte(c))
			if end < 0 {
				return nil, fmt.Errorf("`if`: unterminated string")
			}
			out = append(out, tok{tString, s[i+1 : i+1+end]})
			i += end + 2
		case strings.HasPrefix(s[i:], "==") || strings.HasPrefix(s[i:], "!=") || strings.HasPrefix(s[i:], "&&") || strings.HasPrefix(s[i:], "||"):
			out = append(out, tok{tOp, s[i : i+2]})
			i += 2
		case unicode.IsLetter(c) || c == '_':
			j := i
			for j < len(s) && (unicode.IsLetter(rune(s[j])) || unicode.IsDigit(rune(s[j])) || s[j] == '_') {
				j++
			}
			out = append(out, tok{tIdent, s[i:j]})
			i = j
		default:
			return nil, fmt.Errorf("`if`: unexpected character %q", c)
		}
	}
	return out, nil
}

type condParser struct {
	toks []tok
	pos  int
}

func (p *condParser) peekOp(op string) bool {
	return p.pos < len(p.toks) && p.toks[p.pos].kind == tOp && p.toks[p.pos].val == op
}

func (p *condParser) expr() (condNode, error) {
	l, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.peekOp("||") {
		p.pos++
		r, err := p.and()
		if err != nil {
			return nil, err
		}
		l = orNode{l, r}
	}
	return l, nil
}

func (p *condParser) and() (condNode, error) {
	l, err := p.cmp()
	if err != nil {
		return nil, err
	}
	for p.peekOp("&&") {
		p.pos++
		r, err := p.cmp()
		if err != nil {
			return nil, err
		}
		l = andNode{l, r}
	}
	return l, nil
}

func (p *condParser) cmp() (condNode, error) {
	if p.pos >= len(p.toks) {
		return nil, fmt.Errorf("`if`: expression ends early")
	}
	t := p.toks[p.pos]
	if t.kind == tLParen {
		p.pos++
		n, err := p.expr()
		if err != nil {
			return nil, err
		}
		if p.pos >= len(p.toks) || p.toks[p.pos].kind != tRParen {
			return nil, fmt.Errorf("`if`: missing )")
		}
		p.pos++
		return n, nil
	}
	if t.kind != tIdent {
		return nil, fmt.Errorf("`if`: expected a variable (%s), got %q", strings.Join(ConditionVars, ", "), t.val)
	}
	known := false
	for _, v := range ConditionVars {
		if v == t.val {
			known = true
		}
	}
	if !known {
		return nil, fmt.Errorf("`if`: unknown variable %q (use %s)", t.val, strings.Join(ConditionVars, ", "))
	}
	if p.pos+2 >= len(p.toks) {
		return nil, fmt.Errorf("`if`: expected `%s == \"value\"`", t.val)
	}
	op, val := p.toks[p.pos+1], p.toks[p.pos+2]
	if op.kind != tOp || (op.val != "==" && op.val != "!=") {
		return nil, fmt.Errorf("`if`: expected == or != after %q", t.val)
	}
	if val.kind != tString {
		return nil, fmt.Errorf("`if`: compare %q to a quoted string, e.g. %s == \"main\"", t.val, t.val)
	}
	p.pos += 3
	return cmpNode{ident: t.val, value: val.val, negate: op.val == "!="}, nil
}
