// bootprobe 作为验收专用 guest 的 PID 1，通过串口报告本次启动及内存计数。
package main

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

func main() {
	if err := syscall.Mount("devtmpfs", "/dev", "devtmpfs", 0, ""); err != nil && err != syscall.EBUSY {
		panic(err)
	}
	serial, err := os.OpenFile("/dev/ttyS0", os.O_WRONLY, 0)
	if err != nil {
		panic(err)
	}
	boot := time.Now().UnixNano()
	for n := 1; ; n++ {
		if _, err := fmt.Fprintf(serial, "TIANSHU_GUEST %d %d\n", boot, n); err != nil {
			panic(err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}
