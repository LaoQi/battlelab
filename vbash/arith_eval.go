package vbash

import "strings"

// evalArith 对算术 AST 求值。依赖 shell 状态（变量、命令替换、赋值副作用）。
func (x *expansion) evalArith(n *arithNode) (int, error) {
	if n == nil {
		return 0, runtimeErrf(Pos{}, "syntax error: operand expected")
	}
	switch n.Kind {
	case arithNum:
		return n.Num, nil
	case arithVar:
		if n.Index != nil {
			// 数组下标只求值（保留副作用），结果按 0 处理（与既有行为一致）。
			if _, err := x.evalArith(n.Index); err != nil {
				return 0, err
			}
			return 0, nil
		}
		value, ok := x.env.Lookup(n.Name)
		if !ok {
			if x.env.NounSet {
				return 0, x.runs.unbound(n.Name)
			}
			return 0, nil
		}
		if value == "" {
			return 0, nil
		}
		// 变量内容是表达式（bash：x='1+2'; echo $((x)) → 3），属数据求值，非源码解析。
		return x.arith(value, n.Pos)
	case arithSub:
		text, err := x.expandSegments(n.Word.Segments)
		if err != nil {
			return 0, err
		}
		inner := strings.TrimSpace(text)
		if inner == "" {
			return 0, nil
		}
		return x.arith(inner, n.Pos)
	case arithUnary:
		v, err := x.evalArith(n.X)
		if err != nil {
			return 0, err
		}
		switch n.Op {
		case "+":
			return v, nil
		case "-":
			return -v, nil
		case "!":
			return btoi(v == 0), nil
		case "~":
			return ^v, nil
		}
		return 0, runtimeErrf(n.Pos, "unsupported operator %s", n.Op)
	case arithBinary:
		return x.evalArithBinary(n)
	case arithTernary:
		cond, err := x.evalArith(n.X)
		if err != nil {
			return 0, err
		}
		if cond != 0 {
			return x.evalArith(n.Y)
		}
		return x.evalArith(n.Z)
	case arithAssign:
		return x.evalArithAssign(n)
	case arithIncr:
		return x.evalArithIncr(n)
	case arithCommaKind:
		if _, err := x.evalArith(n.X); err != nil {
			return 0, err
		}
		return x.evalArith(n.Y)
	}
	return 0, runtimeErrf(n.Pos, "syntax error in expression")
}

func (x *expansion) evalArithBinary(n *arithNode) (int, error) {
	switch n.Op {
	case "&&":
		l, err := x.evalArith(n.X)
		if err != nil {
			return 0, err
		}
		if l == 0 {
			return 0, nil
		}
		r, err := x.evalArith(n.Y)
		if err != nil {
			return 0, err
		}
		return btoi(r != 0), nil
	case "||":
		l, err := x.evalArith(n.X)
		if err != nil {
			return 0, err
		}
		if l != 0 {
			return 1, nil
		}
		r, err := x.evalArith(n.Y)
		if err != nil {
			return 0, err
		}
		return btoi(r != 0), nil
	case "**":
		l, err := x.evalArith(n.X)
		if err != nil {
			return 0, err
		}
		r, err := x.evalArith(n.Y)
		if err != nil {
			return 0, err
		}
		if r < 0 {
			return 0, runtimeErrf(n.Pos, "exponent less than 0")
		}
		res := 1
		for i := 0; i < r; i++ {
			res *= l
		}
		return res, nil
	}
	l, err := x.evalArith(n.X)
	if err != nil {
		return 0, err
	}
	r, err := x.evalArith(n.Y)
	if err != nil {
		return 0, err
	}
	return applyArith(n.Op, l, r)
}

func (x *expansion) evalArithAssign(n *arithNode) (int, error) {
	rhs, err := x.evalArith(n.X)
	if err != nil {
		return 0, err
	}
	old, _ := x.env.Lookup(n.Name)
	oldV := 0
	if v, ok := parseInt(old); ok {
		oldV = v
	}
	var res int
	switch n.Op {
	case "=":
		res = rhs
	case "+=":
		res = oldV + rhs
	case "-=":
		res = oldV - rhs
	case "*=":
		res = oldV * rhs
	case "/=":
		if rhs == 0 {
			return 0, runtimeErrf(n.Pos, "division by 0")
		}
		res = oldV / rhs
	case "%=":
		if rhs == 0 {
			return 0, runtimeErrf(n.Pos, "division by 0")
		}
		res = oldV % rhs
	case "<<=":
		res = oldV << uint(rhs)
	case ">>=":
		res = oldV >> uint(rhs)
	case "&=":
		res = oldV & rhs
	case "|=":
		res = oldV | rhs
	case "^=":
		res = oldV ^ rhs
	}
	x.env.Set(n.Name, itoa(res), false)
	return res, nil
}

func (x *expansion) evalArithIncr(n *arithNode) (int, error) {
	if n.Prefix {
		cur := 0
		if text, ok := x.env.Lookup(n.Name); ok {
			if v, ok := parseArithInt(text); ok {
				cur = v
			}
		}
		if n.Op == "++" {
			cur++
		} else {
			cur--
		}
		x.env.Set(n.Name, itoa(cur), false)
		return cur, nil
	}
	v, err := x.evalArith(n.X)
	if err != nil {
		return 0, err
	}
	next := v + 1
	if n.Op == "--" {
		next = v - 1
	}
	x.env.Set(n.Name, itoa(next), false)
	return v, nil
}
