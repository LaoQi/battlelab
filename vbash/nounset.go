package vbash

import "strconv"

func expandUnboundName(seg Segment) (string, bool) {
	if seg.Kind != SegVar {
		return "", false
	}
	switch seg.Inner {
	case "", "?", "#", "@", "*", "$", "-", "0":
		return "", false
	}
	if seg.Inner == "!" {
		return "$!", true
	}
	if n, ok := numericName(seg.Inner); ok {
		return "$" + strconv.Itoa(n), true
	}
	return seg.Inner, true
}

func bracedUnboundName(p *paramExp) (string, bool) {
	if paramExpSuppliesDefault(p) {
		return "", false
	}
	switch p.Name {
	case "", "?", "#", "@", "*", "$", "-", "0":
		return "", false
	}
	if p.Name == "!" {
		return "!", true
	}
	return p.Name, true
}

func paramExpSuppliesDefault(p *paramExp) bool {
	switch p.Op {
	case ":-", "-", ":=", "=", ":+", "+", "?", ":?":
		return true
	}
	return false
}
