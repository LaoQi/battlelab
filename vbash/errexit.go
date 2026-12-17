package vbash

func (r *Runner) checkErrExit(code int, err error) (int, error) {
	if err == nil && code != 0 && r.ErrExit && r.condDepth == 0 {
		err = ExitRequest{Code: code}
	}
	return code, err
}

func (r *Runner) inCondition(fn func() (int, error)) (int, error) {
	r.condDepth++
	defer func() { r.condDepth-- }()
	return fn()
}
