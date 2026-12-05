package runtime

import (
	"debug/pe"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const minValidOCXSizeBytes = 2 * 1024 * 1024

var reFlashFilenameVer = regexp.MustCompile(`(?i)flash(?:64|32)?[_-](\d+)[_.](\d+)[_.](\d+)[_.](\d+)`)

// ValidateOCXFile verifies that path points to an existing 64-bit ActiveX DLL exporting DllGetClassObject.
func ValidateOCXFile(path string) error {
	return validatePE64ActiveX(path, minValidOCXSizeBytes)
}

func validatePE64ActiveX(path string, minSize int64) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("无法读取文件: %w", err)
	}
	if info.IsDir() || info.Size() < minSize {
		return errors.New("所选文件体积过小，不是有效的 64 位 Flash OCX")
	}

	raw, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开文件失败: %w", err)
	}
	defer raw.Close()

	pf, err := pe.NewFile(raw)
	if err != nil {
		return fmt.Errorf("文件不是有效的 Windows PE 组件: %w", err)
	}
	defer pf.Close()

	if pf.Machine == pe.IMAGE_FILE_MACHINE_I386 {
		return errors.New("所选文件为 32 位 Flash 控件，当前仅支持 64 位版本 (Flash64_*.ocx)")
	}
	if pf.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
		return fmt.Errorf("不支持的架构类型 0x%X（需要 x64/AMD64）", pf.Machine)
	}
	if (pf.Characteristics & pe.IMAGE_FILE_DLL) == 0 {
		return errors.New("所选文件不是动态链接库/ActiveX 控件")
	}

	oh, ok := pf.OptionalHeader.(*pe.OptionalHeader64)
	if !ok {
		return errors.New("缺少 PE64 OptionalHeader")
	}
	if pe.IMAGE_DIRECTORY_ENTRY_EXPORT >= len(oh.DataDirectory) {
		return errors.New("PE 导出表缺失，不是有效的 ActiveX 控件")
	}
	expDir := oh.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_EXPORT]
	if expDir.VirtualAddress == 0 || expDir.Size < 40 {
		return errors.New("未找到 PE 导出目录，可能不是 Flash ActiveX 控件")
	}

	hasExport, err := peHasExportSymbol(raw, pf.Sections, expDir.VirtualAddress, "DllGetClassObject")
	if err != nil {
		return err
	}
	if !hasExport {
		return errors.New("所选文件缺少 DllGetClassObject 导出入口（可能为 PPAPI/NPAPI 插件而非 ActiveX 控件）")
	}
	return nil
}

func peHasExportSymbol(r io.ReaderAt, sections []*pe.Section, exportRVA uint32, target string) (bool, error) {
	expOff, ok := rvaToFileOffset(sections, exportRVA)
	if !ok {
		return false, errors.New("无法定位 PE 导出表偏移")
	}
	var dir [40]byte
	if _, err := r.ReadAt(dir[:], int64(expOff)); err != nil {
		return false, fmt.Errorf("读取导出目录失败: %w", err)
	}
	numNames := binary.LittleEndian.Uint32(dir[24:28])
	addrOfNamesRVA := binary.LittleEndian.Uint32(dir[32:36])
	if numNames == 0 || addrOfNamesRVA == 0 {
		return false, nil
	}
	if numNames > 8192 {
		numNames = 8192
	}
	namesOff, ok := rvaToFileOffset(sections, addrOfNamesRVA)
	if !ok {
		return false, nil
	}

	table := make([]byte, numNames*4)
	if _, err := r.ReadAt(table, int64(namesOff)); err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("读取导出符号表失败: %w", err)
	}
	var nameBuf [128]byte
	for i := uint32(0); i < numNames; i++ {
		nameRVA := binary.LittleEndian.Uint32(table[i*4 : i*4+4])
		nameOff, ok := rvaToFileOffset(sections, nameRVA)
		if !ok {
			continue
		}
		n, err := r.ReadAt(nameBuf[:], int64(nameOff))
		if n == 0 && err != nil {
			continue
		}
		sym := readNullTerminatedASCII(nameBuf[:n])
		if sym == target {
			return true, nil
		}
	}
	return false, nil
}

func rvaToFileOffset(sections []*pe.Section, rva uint32) (uint64, bool) {
	for _, s := range sections {
		span := s.VirtualSize
		if s.Size > span {
			span = s.Size
		}
		if rva >= s.VirtualAddress && rva < s.VirtualAddress+span {
			delta := uint64(rva - s.VirtualAddress)
			if delta >= uint64(s.Size) {
				return 0, false
			}
			return uint64(s.Offset) + delta, true
		}
	}
	return 0, false
}

func readNullTerminatedASCII(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func parseVersionFromFilename(path string) string {
	m := reFlashFilenameVer.FindStringSubmatch(filepath.Base(path))
	if len(m) != 5 {
		return ""
	}
	return m[1] + "." + m[2] + "." + m[3] + "." + m[4]
}

func compareVersionQuad(a, b string) int {
	pa := parseQuadParts(a)
	pb := parseQuadParts(b)
	for i := 0; i < 4; i++ {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(strings.ToLower(a), strings.ToLower(b))
}

func parseQuadParts(v string) [4]int {
	var out [4]int
	parts := strings.Split(strings.TrimSpace(v), ".")
	for i := 0; i < 4 && i < len(parts); i++ {
		n, err := strconv.Atoi(parts[i])
		if err == nil && n > 0 {
			out[i] = n
		}
	}
	return out
}
