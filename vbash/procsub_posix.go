//go:build linux || darwin

package vbash

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// fifoOpenWrite 打开命名管道的写端，等消费者把读端打开。
//
// 刻意用 O_NONBLOCK 轮询而不是阻塞 open：阻塞 open 没法被 ctx 取消，
// 「没人读」的写法（`echo <(cmd)`）会永久卡住一个 goroutine。
// 打开成功后 fd 仍是非阻塞的，但已经注册进 Go 的 poller，读写遇 EAGAIN 由运行时
// 等待，语义与阻塞一致；交给外部命令时 `(*os.File).Fd()` 会把它改回阻塞模式，
// 子进程不会继承 O_NONBLOCK。
func fifoOpenWrite(ctx context.Context, path string) (*os.File, error) {
	for {
		f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			return fifoBlocking(f)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !errors.Is(err, syscall.ENXIO) && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(procSubPoll):
		}
	}
}

// fifoOpenRead 打开命名管道的读端。读端用 O_NONBLOCK 是 FIFO 的既有语义
// （没有写者也不阻塞），返回后读写语义与普通管道一致。
func fifoOpenRead(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return fifoBlocking(f)
}

// fifoBlocking 把 O_NONBLOCK 清掉。
//
// 不能省：`(*os.File).Fd()` 只有在 `f.nonblock` 为真时才把 fd 改回阻塞模式，而
// os 包对 `OpenFile` 走的是「调用方自己设了 O_NONBLOCK，就不记 nonblock」的策略
// （见 Go `newFile`：`if nonBlocking { if kind == kindSock { f.nonblock = true } }`）。
// 于是子进程会原样继承 O_NONBLOCK，`cat`/`tee` 读 FIFO 直接 EAGAIN
// （实测报错：`tee: 读取错误: 资源暂时不可用`）。
func fifoBlocking(f *os.File) (*os.File, error) {
	if err := syscall.SetNonblock(int(f.Fd()), false); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
