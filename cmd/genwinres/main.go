package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"
	"strings"

	"ddt-hub/internal/version"
	"ddt-hub/internal/winres"
)

func main() {
	icoPath := flag.String("ico", filepath.Join("assets", "icon.ico"), "Path to source application .ico")
	outPath := flag.String("out", filepath.Join("cmd", "ddthub", "rsrc_windows_amd64.syso"), "Output path for generated amd64 COFF .syso")
	verFlag := flag.String("ver", "", "Override semantic version embedded into Windows resource metadata")
	flag.Parse()

	ver := strings.TrimSpace(*verFlag)
	if ver == "" {
		ver = version.Current()
	}

	icoBytes, err := os.ReadFile(*icoPath)
	if err != nil {
		log.Fatalf("读取图标文件 %s 失败: %v", *icoPath, err)
	}

	sysoBytes, err := winres.BuildAMD64Syso(icoBytes, ver)
	if err != nil {
		log.Fatalf("生成 Windows PE 资源 (.syso) 失败: %v", err)
	}

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		log.Fatalf("创建输出目录失败: %v", err)
	}
	if err := os.WriteFile(*outPath, sysoBytes, 0o644); err != nil {
		log.Fatalf("写入 %s 失败: %v", *outPath, err)
	}
	log.Printf("已生成 Windows 应用资源: %s (v%s, %d bytes)", *outPath, ver, len(sysoBytes))
}
