package vbash

import "errors"

// 算术求值的数据入口：文本来自**数据**（变量内容、${x:off:len} 的下标），
// 不是脚本源码，因此这里仍会解析一次——bash 语义亦然（x='1+2'; echo $((x)) → 3）。
// 源码里的 $(( … )) 由解析期填好 Segment.Arith，执行期直接走 evalArith。
func (x *expansion) arith(text string, pos Pos) (int, error) {
	n, err := parseArith(text, pos)
	if err != nil {
		var se *SyntaxError
		if errors.As(err, &se) {
			return 0, runtimeErrf(pos, "%s", se.Msg)
		}
		return 0, err
	}
	return x.evalArith(n)
}

func (x *expansion) evalArithSeg(seg Segment) (int, error) {
	if seg.Arith == nil {
		return 0, runtimeErrf(seg.Pos, "内部错误：算术段未经解析：%s", seg.Text)
	}
	return x.evalArith(seg.Arith)
}

func applyArith(op string, l, r int) (int, error) {
	switch op {
	case "||":
		if l != 0 || r != 0 {
			return 1, nil
		}
		return 0, nil
	case "&&":
		if l != 0 && r != 0 {
			return 1, nil
		}
		return 0, nil
	case "|":
		return l | r, nil
	case "^":
		return l ^ r, nil
	case "&":
		return l & r, nil
	case "==":
		return btoi(l == r), nil
	case "!=":
		return btoi(l != r), nil
	case "<":
		return btoi(l < r), nil
	case ">":
		return btoi(l > r), nil
	case "<=":
		return btoi(l <= r), nil
	case ">=":
		return btoi(l >= r), nil
	case "<<":
		return l << uint(r), nil
	case ">>":
		return l >> uint(r), nil
	case "+":
		return l + r, nil
	case "-":
		return l - r, nil
	case "*":
		return l * r, nil
	case "/":
		if r == 0 {
			return 0, runtimeErrf(Pos{}, "division by 0")
		}
		return l / r, nil
	case "%":
		if r == 0 {
			return 0, runtimeErrf(Pos{}, "division by 0")
		}
		return l % r, nil
	}
	return 0, runtimeErrf(Pos{}, "unsupported operator %s", op)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
