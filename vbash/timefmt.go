package vbash

import (
	"io"
	"strconv"
	"strings"
	"time"
)

const (
	posixTimeFormat = "real %2R\nuser %2U\nsys %2S"
	bashTimeFormat  = "\nreal\t%3lR\nuser\t%3lU\nsys\t%3lS"
)

var timePrecs = [7]int64{0, 100000, 10000, 1000, 100, 10, 1}

var timeMaxvals = [7]int64{1, 10, 100, 1000, 10000, 100000, 10000000}

type timeStat struct {
	sec  int64
	usec int64
}

func statOf(d time.Duration) timeStat {
	if d < 0 {
		d = 0
	}
	us := int64(d / time.Microsecond)
	return timeStat{sec: us / 1000000, usec: us % 1000000}
}

func (r *Runner) reportTime(pl *Pipeline, w io.Writer, real, user, sys time.Duration) {
	if w == nil {
		return
	}
	format := bashTimeFormat
	switch {
	case pl.TimePosix:
		format = posixTimeFormat
	default:
		if v, ok := r.Env.Lookup("TIMEFORMAT"); ok {
			if v == "" {
				return
			}
			format = v
		}
	}
	var cpu int64
	if real > 0 {
		cpu = int64(user+sys) * 10000 / int64(real)
	}
	out, bad, ok := expandTimeFormat(format, statOf(real), statOf(user), statOf(sys), cpu)
	if !ok {
		r.diagf(w, pl.Pos, "TIMEFORMAT: `%s': invalid format character", string([]byte{bad}))
		return
	}
	_, _ = io.WriteString(w, out+"\n")
}

func mkTimeFmt(prec int, lng bool, st timeStat) string {
	var b strings.Builder
	sec, frac := st.sec, st.usec
	if lng {
		min := sec / 60
		sec %= 60
		b.WriteString(strconv.FormatInt(min, 10))
		b.WriteByte('m')
	}
	b.WriteString(strconv.FormatInt(sec, 10))
	if prec != 0 {
		if prec != 6 {
			maxval := timeMaxvals[6-prec]
			f := frac / maxval
			if frac%maxval >= maxval/2 {
				f++
			}
			frac = f * (1000000 / timeMaxvals[prec])
		}
		b.WriteByte('.')
		for i := 1; i <= prec; i++ {
			b.WriteByte(byte(frac/timePrecs[i]) + '0')
			frac %= timePrecs[i]
		}
	}
	if lng {
		b.WriteByte('s')
	}
	return b.String()
}

func expandTimeFormat(format string, real, user, sys timeStat, cpu int64) (string, byte, bool) {
	var b strings.Builder
	for i := 0; i < len(format); i++ {
		c := format[i]
		if c != '%' || i+1 >= len(format) {
			b.WriteByte(c)
			continue
		}
		if format[i+1] == '%' {
			b.WriteByte('%')
			i++
			continue
		}
		if format[i+1] == 'P' {
			i++
			b.WriteString(mkTimeFmt(2, false, timeStat{sec: cpu / 100, usec: (cpu % 100) * 10}))
			continue
		}
		prec := 3
		lng := false
		j := i + 1
		if format[j] >= '0' && format[j] <= '9' {
			prec = int(format[j] - '0')
			if prec > 6 {
				prec = 6
			}
			j++
		}
		if j < len(format) && format[j] == 'l' {
			lng = true
			j++
		}
		if j >= len(format) {
			return "", 0, false
		}
		var st timeStat
		switch format[j] {
		case 'R', 'E':
			st = real
		case 'U':
			st = user
		case 'S':
			st = sys
		default:
			return "", format[j], false
		}
		i = j
		b.WriteString(mkTimeFmt(prec, lng, st))
	}
	return b.String(), 0, true
}
