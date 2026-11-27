//go:build !linux && !darwin

package vbash

import (
	"context"
	"errors"
	"os"
)

// 没有 FIFO 的平台（Windows）：`plat.Mkfifo == nil`，`procSubstitution` 在展开期
// 就报 UnsupportedError，这两个函数永远不会被调用。保留它们只是为了让实现文件
// 不需要按平台拆两份。

var errNoFifo = errors.New("命名管道不可用")

func fifoOpenWrite(context.Context, string) (*os.File, error) { return nil, errNoFifo }

func fifoOpenRead(string) (*os.File, error) { return nil, errNoFifo }
