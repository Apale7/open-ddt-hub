package winres

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"math"
	"unicode/utf16"

	"ddt-hub/internal/version"
)

const (
	rtIcon      uint16 = 3
	rtGroupIcon uint16 = 14
	rtVersion   uint16 = 16
	rtManifest  uint16 = 24
	langNeutral uint16 = 0x0409
)

// RenderRoundedIcon crops centerPadRatio from src, resizes with area-box + bilinear filtering to targetSize,
// and applies a smooth 4x-supersampled squircle-rounded-rect alpha mask suitable for Windows 11 taskbar/Explorer.
func RenderRoundedIcon(src image.Image, targetSize int, centerCropRatio float64) *image.NRGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	side := sw
	if sh < side {
		side = sh
	}
	if centerCropRatio < 0 || centerCropRatio > 0.25 {
		centerCropRatio = 0.06
	}
	trim := int(math.Round(float64(side) * centerCropRatio))
	cropSide := side - 2*trim
	if cropSide < 16 {
		cropSide = side
		trim = 0
	}
	x0 := b.Min.X + (sw-cropSide)/2
	y0 := b.Min.Y + (sh-cropSide)/2

	// Convert cropped region to NRGBA once for fast sampling
	cropped := image.NewNRGBA(image.Rect(0, 0, cropSide, cropSide))
	draw.Draw(cropped, cropped.Bounds(), src, image.Pt(x0, y0), draw.Src)

	dst := image.NewNRGBA(image.Rect(0, 0, targetSize, targetSize))
	scale := float64(cropSide) / float64(targetSize)
	radius := float64(targetSize) * 0.215 // Crisp Win11 rounded-square corner radius
	half := float64(targetSize) * 0.5
	innerHalf := half - radius

	for dy := 0; dy < targetSize; dy++ {
		sy0 := float64(dy) * scale
		sy1 := float64(dy+1) * scale
		iy0 := int(math.Floor(sy0))
		iy1 := int(math.Ceil(sy1))
		if iy1 <= iy0 {
			iy1 = iy0 + 1
		}
		if iy1 > cropSide {
			iy1 = cropSide
		}

		for dx := 0; dx < targetSize; dx++ {
			// 4x4 supersampled rounded-rect coverage
			cov := 0
			for sySub := 0; sySub < 4; sySub++ {
				py := float64(dy) + (float64(sySub)+0.5)*0.25
				qy := math.Abs(py-half) - innerHalf
				if qy < 0 {
					qy = 0
				}
				for sxSub := 0; sxSub < 4; sxSub++ {
					px := float64(dx) + (float64(sxSub)+0.5)*0.25
					qx := math.Abs(px-half) - innerHalf
					if qx < 0 {
						qx = 0
					}
					if qx*qx+qy*qy <= radius*radius {
						cov++
					}
				}
			}
			if cov == 0 {
				continue
			}

			sx0 := float64(dx) * scale
			sx1 := float64(dx+1) * scale
			ix0 := int(math.Floor(sx0))
			ix1 := int(math.Ceil(sx1))
			if ix1 <= ix0 {
				ix1 = ix0 + 1
			}
			if ix1 > cropSide {
				ix1 = cropSide
			}

			var rSum, gSum, bSum, wSum float64
			for sy := iy0; sy < iy1; sy++ {
				wy := math.Min(sy1, float64(sy+1)) - math.Max(sy0, float64(sy))
				if wy <= 0 {
					continue
				}
				rowOff := sy * cropped.Stride
				for sx := ix0; sx < ix1; sx++ {
					wx := math.Min(sx1, float64(sx+1)) - math.Max(sx0, float64(sx))
					if wx <= 0 {
						continue
					}
					w := wx * wy
					off := rowOff + sx*4
					rSum += float64(cropped.Pix[off+0]) * w
					gSum += float64(cropped.Pix[off+1]) * w
					bSum += float64(cropped.Pix[off+2]) * w
					wSum += w
				}
			}
			if wSum <= 0 {
				continue
			}
			alpha := uint8((cov*255 + 8) / 16)
			dst.SetNRGBA(dx, dy, color.NRGBA{
				R: uint8(math.Min(255, math.Round(rSum/wSum))),
				G: uint8(math.Min(255, math.Round(gSum/wSum))),
				B: uint8(math.Min(255, math.Round(bSum/wSum))),
				A: alpha,
			})
		}
	}
	return dst
}

// BuildMultiSizeICO generates a standard multi-resolution .ico binary (16, 24, 32, 48, 64, 128, 256 px PNG frames)
// and also returns the 256x256 PNG bytes for web/favicon usage.
func BuildMultiSizeICO(src image.Image) (icoBytes []byte, png256 []byte, err error) {
	sizes := []int{16, 24, 32, 48, 64, 128, 256}
	frames := make([][]byte, len(sizes))

	for i, sz := range sizes {
		img := RenderRoundedIcon(src, sz, 0.06)
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, img); err != nil {
			return nil, nil, fmt.Errorf("encode %dx%d png: %w", sz, sz, err)
		}
		frames[i] = buf.Bytes()
		if sz == 256 {
			png256 = frames[i]
		}
	}

	var out bytes.Buffer
	// ICONDIR header (6 bytes)
	_ = binary.Write(&out, binary.LittleEndian, uint16(0))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1)) // 1 = ICO
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(sizes)))

	dataOffset := uint32(6 + 16*len(sizes))
	for i, sz := range sizes {
		dimByte := uint8(sz)
		if sz >= 256 {
			dimByte = 0
		}
		out.WriteByte(dimByte) // bWidth
		out.WriteByte(dimByte) // bHeight
		out.WriteByte(0)       // bColorCount
		out.WriteByte(0)       // bReserved
		_ = binary.Write(&out, binary.LittleEndian, uint16(1))                 // wPlanes
		_ = binary.Write(&out, binary.LittleEndian, uint16(32))                // wBitCount
		_ = binary.Write(&out, binary.LittleEndian, uint32(len(frames[i])))    // dwBytesInRes
		_ = binary.Write(&out, binary.LittleEndian, dataOffset)                // dwImageOffset
		dataOffset += uint32(len(frames[i]))
	}
	for _, fr := range frames {
		out.Write(fr)
	}
	return out.Bytes(), png256, nil
}

type icoDirEntry struct {
	Width      byte
	Height     byte
	ColorCount byte
	Reserved   byte
	Planes     uint16
	BitCount   uint16
	BytesInRes uint32
	ImageOff   uint32
}

func splitICOForPE(ico []byte) (groupIcon []byte, iconBlobs [][]byte, err error) {
	if len(ico) < 6 {
		return nil, nil, fmt.Errorf("ico too short")
	}
	typ := binary.LittleEndian.Uint16(ico[2:4])
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	if typ != 1 || count <= 0 || len(ico) < 6+count*16 {
		return nil, nil, fmt.Errorf("invalid ico header")
	}

	var grp bytes.Buffer
	_ = binary.Write(&grp, binary.LittleEndian, uint16(0))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(1))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(count))

	iconBlobs = make([][]byte, count)
	for i := 0; i < count; i++ {
		off := 6 + i*16
		var e icoDirEntry
		_ = binary.Read(bytes.NewReader(ico[off:off+16]), binary.LittleEndian, &e)
		end := int(e.ImageOff) + int(e.BytesInRes)
		if int(e.ImageOff) < 0 || end > len(ico) {
			return nil, nil, fmt.Errorf("ico entry %d out of bounds", i)
		}
		iconBlobs[i] = ico[e.ImageOff:end]

		// GRPICONDIRENTRY (14 bytes: replaces 4-byte ImageOffset with 2-byte nID = i+1)
		grp.WriteByte(e.Width)
		grp.WriteByte(e.Height)
		grp.WriteByte(e.ColorCount)
		grp.WriteByte(e.Reserved)
		_ = binary.Write(&grp, binary.LittleEndian, e.Planes)
		_ = binary.Write(&grp, binary.LittleEndian, e.BitCount)
		_ = binary.Write(&grp, binary.LittleEndian, e.BytesInRes)
		_ = binary.Write(&grp, binary.LittleEndian, uint16(i+1))
	}
	return grp.Bytes(), iconBlobs, nil
}

func buildAppManifestXML() []byte {
	const xmlStr = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0" xmlns:asmv3="urn:schemas-microsoft-com:asm.v3">
  <assemblyIdentity type="win32" name="DDTHub.Desktop" version="1.0.0.0" processorArchitecture="amd64"/>
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
  <asmv3:application>
    <asmv3:windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2, PerMonitor</dpiAwareness>
      <longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>
    </asmv3:windowsSettings>
  </asmv3:application>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
    </application>
  </compatibility>
</assembly>`
	return []byte(xmlStr)
}

func writeAligned4(buf *bytes.Buffer) {
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
}

func writeUTF16Z(buf *bytes.Buffer, s string) {
	u := utf16.Encode([]rune(s))
	for _, ch := range u {
		_ = binary.Write(buf, binary.LittleEndian, ch)
	}
	_ = binary.Write(buf, binary.LittleEndian, uint16(0))
}

func buildVersionNode(wType uint16, key string, val []byte, children [][]byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, uint16(0)) // wLength placeholder
	if wType == 1 {
		// Text value length is in WCHARs (including null terminator)
		_ = binary.Write(&b, binary.LittleEndian, uint16(len(val)/2))
	} else {
		_ = binary.Write(&b, binary.LittleEndian, uint16(len(val)))
	}
	_ = binary.Write(&b, binary.LittleEndian, wType)
	writeUTF16Z(&b, key)
	writeAligned4(&b)
	if len(val) > 0 {
		b.Write(val)
		writeAligned4(&b)
	}
	for _, ch := range children {
		writeAligned4(&b)
		b.Write(ch)
	}
	raw := b.Bytes()
	binary.LittleEndian.PutUint16(raw[0:2], uint16(len(raw)))
	return raw
}

func buildStringEntry(k, v string) []byte {
	var vb bytes.Buffer
	writeUTF16Z(&vb, v)
	return buildVersionNode(1, k, vb.Bytes(), nil)
}

func buildVSVersionInfo(verStr string) []byte {
	norm := version.Normalize(verStr)
	if norm == "" {
		norm = "0.1.0"
	}
	q := version.WindowsQuad(norm)
	fileVerMS := (uint32(q[0]) << 16) | uint32(q[1])
	fileVerLS := (uint32(q[2]) << 16) | uint32(q[3])

	// VS_FIXEDFILEINFO (52 bytes)
	var ffi bytes.Buffer
	_ = binary.Write(&ffi, binary.LittleEndian, uint32(0xFEEF04BD)) // dwSignature
	_ = binary.Write(&ffi, binary.LittleEndian, uint32(0x00010000)) // dwStrucVersion
	_ = binary.Write(&ffi, binary.LittleEndian, fileVerMS)
	_ = binary.Write(&ffi, binary.LittleEndian, fileVerLS)
	_ = binary.Write(&ffi, binary.LittleEndian, fileVerMS)
	_ = binary.Write(&ffi, binary.LittleEndian, fileVerLS)
	_ = binary.Write(&ffi, binary.LittleEndian, uint32(0x3F))       // dwFileFlagsMask
	_ = binary.Write(&ffi, binary.LittleEndian, uint32(0))          // dwFileFlags
	_ = binary.Write(&ffi, binary.LittleEndian, uint32(0x00040004)) // VOS_NT_WINDOWS32
	_ = binary.Write(&ffi, binary.LittleEndian, uint32(0x00000001)) // VFT_APP
	_ = binary.Write(&ffi, binary.LittleEndian, uint32(0))          // VFT2_UNKNOWN
	_ = binary.Write(&ffi, binary.LittleEndian, uint32(0))
	_ = binary.Write(&ffi, binary.LittleEndian, uint32(0))

	dotVer := fmt.Sprintf("%d.%d.%d.%d", q[0], q[1], q[2], q[3])
	strTable := buildVersionNode(1, "080404B0", nil, [][]byte{
		buildStringEntry("CompanyName", "DDT Hub"),
		buildStringEntry("FileDescription", "DDT Hub 弹弹堂经典服工作台"),
		buildStringEntry("FileVersion", dotVer),
		buildStringEntry("InternalName", "ddthub"),
		buildStringEntry("OriginalFilename", "DDTHub.exe"),
		buildStringEntry("ProductName", "DDT Hub"),
		buildStringEntry("ProductVersion", "v"+norm),
	})
	strFileInfo := buildVersionNode(1, "StringFileInfo", nil, [][]byte{strTable})

	var transVal bytes.Buffer
	_ = binary.Write(&transVal, binary.LittleEndian, uint16(0x0804))
	_ = binary.Write(&transVal, binary.LittleEndian, uint16(0x04B0))
	varInfo := buildVersionNode(0, "Translation", transVal.Bytes(), nil)
	varFileInfo := buildVersionNode(1, "VarFileInfo", nil, [][]byte{varInfo})

	return buildVersionNode(0, "VS_VERSION_INFO", ffi.Bytes(), [][]byte{strFileInfo, varFileInfo})
}

type resItem struct {
	typeID uint16
	nameID uint16
	data   []byte
}

// BuildAMD64Syso compiles an x86_64 Windows COFF .syso object file containing:
//   - RT_ICON + RT_GROUP_ICON (ID 1) from icoBytes
//   - RT_VERSION (ID 1) for verStr
//   - RT_MANIFEST (ID 1) with PerMonitorV2 DPI & CommonControls v6
func BuildAMD64Syso(icoBytes []byte, verStr string) ([]byte, error) {
	grpIcon, iconFrames, err := splitICOForPE(icoBytes)
	if err != nil {
		return nil, err
	}

	var items []resItem
	for i, fr := range iconFrames {
		items = append(items, resItem{typeID: rtIcon, nameID: uint16(i + 1), data: fr})
	}
	items = append(items,
		resItem{typeID: rtGroupIcon, nameID: 1, data: grpIcon},
		resItem{typeID: rtVersion, nameID: 1, data: buildVSVersionInfo(verStr)},
		resItem{typeID: rtManifest, nameID: 1, data: buildAppManifestXML()},
	)

	// Group by sorted typeID: 3 (RT_ICON), 14 (RT_GROUP_ICON), 16 (RT_VERSION), 24 (RT_MANIFEST)
	typeOrder := []uint16{rtIcon, rtGroupIcon, rtVersion, rtManifest}
	byType := make(map[uint16][]resItem, len(typeOrder))
	for _, it := range items {
		byType[it.typeID] = append(byType[it.typeID], it)
	}

	// Compute deterministic layout offsets inside .rsrc section:
	// [Root Dir: 16 + 4*8 = 48B]
	// [Level2 Dirs per type: sum(16 + len(byType[t])*8)]
	// [Level3 Dirs per item: totalItems * (16 + 8) = totalItems * 24]
	// [DataEntries per item: totalItems * 16]
	// [Aligned Payloads]
	totalItems := len(items)
	rootDirSize := 16 + len(typeOrder)*8
	lvl2Offset := rootDirSize
	lvl2Offsets := make(map[uint16]int, len(typeOrder))
	cur := lvl2Offset
	for _, t := range typeOrder {
		lvl2Offsets[t] = cur
		cur += 16 + len(byType[t])*8
	}
	lvl3Base := cur
	dataEntryBase := lvl3Base + totalItems*24
	payloadBase := dataEntryBase + totalItems*16
	if payloadBase%8 != 0 {
		payloadBase += 8 - (payloadBase % 8)
	}

	var rsrc bytes.Buffer
	writeDirHeader := func(idCount int) {
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(idCount))
	}
	writeDirEntry := func(id uint16, targetOffset int, isSubdir bool) {
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(id))
		off := uint32(targetOffset)
		if isSubdir {
			off |= 0x80000000
		}
		_ = binary.Write(&rsrc, binary.LittleEndian, off)
	}

	// 1. Root Directory
	writeDirHeader(len(typeOrder))
	for _, t := range typeOrder {
		writeDirEntry(t, lvl2Offsets[t], true)
	}

	// 2. Level 2 Directories (Name/IDs per Type)
	itemIdx := 0
	for _, t := range typeOrder {
		list := byType[t]
		writeDirHeader(len(list))
		for _, it := range list {
			lvl3Off := lvl3Base + itemIdx*24
			writeDirEntry(it.nameID, lvl3Off, true)
			itemIdx++
		}
	}

	// 3. Level 3 Directories (Language -> DataEntry)
	for i := 0; i < totalItems; i++ {
		writeDirHeader(1)
		deOff := dataEntryBase + i*16
		writeDirEntry(langNeutral, deOff, false)
	}

	// Precompute payload offsets & relocations
	payloadOffsets := make([]int, totalItems)
	pCur := payloadBase
	for i := 0; i < totalItems; i++ {
		if pCur%8 != 0 {
			pCur += 8 - (pCur % 8)
		}
		payloadOffsets[i] = pCur
		pCur += len(byTypeOrderedItem(typeOrder, byType, i).data)
	}

	// 4. IMAGE_RESOURCE_DATA_ENTRY array (OffsetToData gets ADDR32NB relocation relative to .rsrc symbol)
	relocVAs := make([]uint32, totalItems)
	for i := 0; i < totalItems; i++ {
		it := byTypeOrderedItem(typeOrder, byType, i)
		relocVAs[i] = uint32(rsrc.Len())
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(payloadOffsets[i])) // OffsetToData
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(len(it.data)))      // Size
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))                 // CodePage
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))                 // Reserved
	}

	// Pad to payloadBase and emit payloads
	for rsrc.Len() < payloadBase {
		rsrc.WriteByte(0)
	}
	for i := 0; i < totalItems; i++ {
		for rsrc.Len() < payloadOffsets[i] {
			rsrc.WriteByte(0)
		}
		it := byTypeOrderedItem(typeOrder, byType, i)
		rsrc.Write(it.data)
	}
	for rsrc.Len()%8 != 0 {
		rsrc.WriteByte(0)
	}
	rsrcBytes := rsrc.Bytes()

	// Assemble COFF object:
	// [20B FileHeader] + [40B SectionHeader] + [rsrcBytes] + [totalItems*10B Relocations] + [18B SymbolTable] + [4B StringTable]
	const fileHdrSize = 20
	const secHdrSize = 40
	rawOffset := uint32(fileHdrSize + secHdrSize)
	relocOffset := rawOffset + uint32(len(rsrcBytes))
	symOffset := relocOffset + uint32(totalItems*10)

	var coff bytes.Buffer
	// IMAGE_FILE_HEADER (20 bytes)
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0x8664)) // IMAGE_FILE_MACHINE_AMD64
	_ = binary.Write(&coff, binary.LittleEndian, uint16(1))      // NumberOfSections
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))      // TimeDateStamp
	_ = binary.Write(&coff, binary.LittleEndian, symOffset)      // PointerToSymbolTable
	_ = binary.Write(&coff, binary.LittleEndian, uint32(1))      // NumberOfSymbols
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))      // SizeOfOptionalHeader
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))      // Characteristics

	// IMAGE_SECTION_HEADER (40 bytes)
	var secName [8]byte
	copy(secName[:], ".rsrc")
	coff.Write(secName[:])
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                // VirtualSize
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                // VirtualAddress
	_ = binary.Write(&coff, binary.LittleEndian, uint32(len(rsrcBytes)))   // SizeOfRawData
	_ = binary.Write(&coff, binary.LittleEndian, rawOffset)                // PointerToRawData
	_ = binary.Write(&coff, binary.LittleEndian, relocOffset)              // PointerToRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                // PointerToLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint16(totalItems))       // NumberOfRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))                // NumberOfLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0x40000040))       // CNT_INITIALIZED_DATA | MEM_READ

	// Section Raw Data
	coff.Write(rsrcBytes)

	// Relocations (10 bytes each: VirtualAddress[4], SymbolTableIndex[4], Type[2])
	const imageRelAMD64Addr32NB uint16 = 0x0003
	for _, va := range relocVAs {
		_ = binary.Write(&coff, binary.LittleEndian, va)
		_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // symbol 0 (.rsrc)
		_ = binary.Write(&coff, binary.LittleEndian, imageRelAMD64Addr32NB)
	}

	// Symbol Table: 1 entry (18 bytes) for ".rsrc" section symbol
	coff.Write(secName[:])                                   // Name[8]
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))  // Value
	_ = binary.Write(&coff, binary.LittleEndian, int16(1))   // SectionNumber = 1
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))  // Type
	coff.WriteByte(3)                                        // StorageClass = IMAGE_SYM_CLASS_STATIC (3)
	coff.WriteByte(0)                                        // NumberOfAuxSymbols = 0

	// Empty COFF String Table (4 bytes size = 4)
	_ = binary.Write(&coff, binary.LittleEndian, uint32(4))

	return coff.Bytes(), nil
}

func byTypeOrderedItem(typeOrder []uint16, byType map[uint16][]resItem, flatIdx int) resItem {
	cur := 0
	for _, t := range typeOrder {
		list := byType[t]
		if flatIdx < cur+len(list) {
			return list[flatIdx-cur]
		}
		cur += len(list)
	}
	return resItem{}
}
