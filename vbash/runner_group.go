package vbash

import "errors"

const maxFuncDepth = 512

type funcDef struct {
	name string
	body *Command
	// redirs 是定义在函数上的重定向（`f() { …; } > log`）：bash 在**每次调用**时
	// 套用（重新打开，`>` 每次都截断），不是定义时。
	redirs []*Redirect
}

func (r *Runner) runSubshell(list *List, io *IO) (int, error) {
	// 子 shell 用自己的 fd 表：`( exec > f )` 不得外泄到父 shell（bash 语义）。
	io = io.clone()
	sub := r.branch(r.Env.Clone(), io)
	sub.ErrExit = r.ErrExit
	sub.NoClobber = r.NoClobber
	code, err := sub.runList(list, io)
	var exitReq ExitRequest
	if err != nil && asExit(err, &exitReq) {
		return exitReq.Code, nil
	}
	return code, err
}

func (r *Runner) runBraceGroup(list *List, io *IO) (int, error) {
	return r.runList(list, io)
}

func asExit(err error, target *ExitRequest) bool {
	e, ok := err.(ExitRequest)
	if ok {
		*target = e
		return true
	}
	return false
}

func (r *Runner) registerFunc(def *FuncDef) {
	if r.funcs == nil {
		r.funcs = map[string]*funcDef{}
	}
	r.funcs[def.Name] = &funcDef{name: def.Name, body: def.Body, redirs: def.Redirs}
}

func (r *Runner) callFunc(name string, argv []string, io *IO, pos Pos) (int, bool, error) {
	if r.funcs == nil {
		return 0, false, nil
	}
	fn, ok := r.funcs[name]
	if !ok {
		return 0, false, nil
	}
	if r.funcDepth >= maxFuncDepth {
		r.diagfName(io.Err, pos, name, "maximum function nesting level exceeded (%d)", maxFuncDepth)
		return 1, true, nil
	}
	savedEnv := r.Env
	savedExpn := r.expn
	savedArgs := r.Env.Args()
	local := r.Env.Clone()
	local.SetArgs(argv[1:])
	local.arg0 = name
	local.inFunc = true
	savedLoop := r.loopNest
	r.loopNest = 0
	defer func() { r.loopNest = savedLoop }()
	r.Env = local
	r.expn = &expansion{env: local, runs: r, io: r.IO}
	defer func() {
		r.Env = savedEnv
		r.expn = savedExpn
		savedEnv.SetArgs(savedArgs)
	}()
	// 函数定义上的重定向按调用时套用；失败只让这次调用失败（bash 语义）。
	callIO, cleanup, err := r.applyRedirectList(fn.redirs, io)
	if err != nil {
		if errors.Is(err, errRedirectFailed) {
			return 1, true, nil
		}
		return 1, true, err
	}
	if cleanup != nil {
		defer cleanup()
	}
	r.funcDepth++
	code, err := r.runFuncBody(fn, callIO)
	r.funcDepth--
	var ret ReturnRequest
	if err != nil {
		if e, ok := err.(ReturnRequest); ok {
			ret = e
			r.Env = savedEnv
			r.expn = savedExpn
			savedEnv.SetStatus(ret.Code)
			return ret.Code, true, nil
		}
	}
	return code, true, err
}

func (r *Runner) runFuncBody(fn *funcDef, io *IO) (int, error) {
	if fn.body.Group != nil {
		return r.runList(fn.body.Group, io)
	}
	return r.runCommand(fn.body, io)
}
