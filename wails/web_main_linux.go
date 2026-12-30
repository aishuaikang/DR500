//go:build server

package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"dr500/internal/gnss"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:8080", "HTTP 监听地址")
	serial := flag.String("gnss", "/dev/ttyUSB0", "定位串口 (115200 8N1)")
	dir := flag.String("state", "/var/lib/dr500", "信号控制系统配置和任务目录")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var receiver gnss.Receiver
	go receiver.Run(ctx, *serial)
	controller := NewController()
	controller.loadLogPreferences(filepath.Join(*dir, "log-filters.json"))
	service := newInterfaceService(controller, *dir)
	service.start()
	defer controller.Disconnect()
	defer service.close()
	server := http.Server{
		Addr: *addr, Handler: webHandler(service, &receiver),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	select {
	case err := <-done:
		log.Fatal(err)
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Println(err)
		}
		if !service.canQuit() {
			if _, err := service.StopOutput(); err != nil {
				log.Println(err)
			}
			for !service.canQuit() && shutdown.Err() == nil {
				time.Sleep(100 * time.Millisecond)
			}
		}
	}
}
