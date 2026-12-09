//go:build windows

package shell

import (
	"errors"
	"fmt"
	"math"
	"syscall"
	"unsafe"
)

// Pure-Go D3D11 SwapChain zero-readback GPU compositor for --live-canvas:
//
// WGC captures the target game HWND straight into a GPU-resident ID3D11Texture2D on the same
// ID3D11Device. This renderer copies that texture VRAM->VRAM into a persistent DEFAULT texture
// (releasing the WGC frame immediately without stalling the pool) and composites:
//   Layer 0: Game frame (hardware bilinear fit into 5:3 dstRC, opaque alpha=1.0)
//   Layer 1: Optional Playmod mask/HUD static premultiplied BGRA texture (uploaded only on diff)
//   Layer 2: Optional PVP HUD static premultiplied BGRA texture (uploaded only on diff)
//   Layer 3: Live OS cursor premultiplied BGRA sprite (uploaded only when HCURSOR/size changes)
//
// Zero D3D11_USAGE_STAGING textures, zero ID3D11DeviceContext::Map readbacks, zero SHM pixel
// double-buffering, and zero CPU HALFTONE StretchDIBits.

const (
	dxgiUsageRenderTargetOutput = 0x20
	dxgiScalingStretch          = 0
	dxgiSwapEffectDiscard         = 0
	dxgiSwapEffectSeq             = 1
	dxgiSwapEffectFlipSeq         = 3
	dxgiSwapEffectFlipDiscard     = 4
	dxgiAlphaModeUnspecified      = 0
	dxgiAlphaModeIgnore           = 3
	dxgiMWANoAltEnter             = 0x2
	dxgiSwapChainFlagAllowTearing = 0x00000800
	dxgiSwapChainFlagFlipOnlyMask = dxgiSwapChainFlagAllowTearing | 0x00000020 | 0x00000040 | 0x00000400 // ALLOW_TEARING | RESTRICTED_CONTENT | RESTRICT_SHARED_RESOURCE_DRIVER | FOREGROUND_LAYER

	dxgiErrDeviceRemoved = 0x887A0005
	dxgiErrDeviceReset   = 0x887A0007

	d3d11UsageDefault        = 0
	d3d11BindConstantBuffer  = 0x4
	d3d11BindShaderResource  = 0x8
	d3d11PrimitiveTriStrip   = 5 // D3D11_PRIMITIVE_TOPOLOGY_TRIANGLESTRIP (4 is TRIANGLELIST!)
	d3d11FilterLinear        = 0x15
	d3d11TextureAddressClamp = 3
	d3d11ComparisonNever     = 1
	d3d11FillSolid           = 3
	d3d11CullNone            = 1
	d3d11BlendOne            = 2
	d3d11BlendInvSrcAlpha    = 6
	d3d11BlendOpAdd          = 1
	d3d11ColorWriteEnableAll = 0x0F
)

var (
	iidIDXGIAdapter  = comGUID{0x2411E7E1, 0x12AC, 0x4CCF, [8]byte{0xBD, 0x14, 0x97, 0x98, 0xE8, 0x53, 0x4D, 0xC0}}
	iidIDXGIFactory2 = comGUID{0x50C83A1C, 0xE072, 0x4C48, [8]byte{0x87, 0xB0, 0x36, 0x30, 0xFA, 0x36, 0xA6, 0xD0}}
)

// Precompiled SM 4.0 DXBC shaders (compiled with Microsoft HLSL Compiler 10.1 / d3dcompiler_47.dll).
// Zero runtime dependency on d3dcompiler_47.dll.
//
// HLSL source:
//   cbuffer QuadCB : register(b0) { float4 dstRect; float4 srcRect; };
//   struct VSOut { float4 pos : SV_POSITION; float2 uv : TEXCOORD0; };
//   VSOut main(uint vid : SV_VertexID) {
//       float2 c = float2(vid & 1, vid >> 1);
//       VSOut o;
//       o.pos = float4(dstRect.xy + c * dstRect.zw, 0.0, 1.0);
//       o.uv  = srcRect.xy + c * srcRect.zw;
//       return o;
//   }
var dxbcQuadVS = []byte{ // 820 bytes
	0x44, 0x58, 0x42, 0x43, 0xD3, 0x49, 0x4C, 0x9F, 0x9E, 0xD7, 0x34, 0x8C, 0x22, 0x32, 0x82, 0x14,
	0x2F, 0x24, 0x3C, 0x0B, 0x01, 0x00, 0x00, 0x00, 0x34, 0x03, 0x00, 0x00, 0x05, 0x00, 0x00, 0x00,
	0x34, 0x00, 0x00, 0x00, 0x10, 0x01, 0x00, 0x00, 0x44, 0x01, 0x00, 0x00, 0x9C, 0x01, 0x00, 0x00,
	0xB8, 0x02, 0x00, 0x00, 0x52, 0x44, 0x45, 0x46, 0xD4, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x44, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x1C, 0x00, 0x00, 0x00, 0x00, 0x04, 0xFE, 0xFF,
	0x00, 0x81, 0x00, 0x00, 0xAC, 0x00, 0x00, 0x00, 0x3C, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x51, 0x75, 0x61, 0x64, 0x43, 0x42, 0x00, 0xAB,
	0x3C, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x5C, 0x00, 0x00, 0x00, 0x20, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x8C, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x10, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x94, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0xA4, 0x00, 0x00, 0x00, 0x10, 0x00, 0x00, 0x00, 0x10, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
	0x94, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x64, 0x73, 0x74, 0x52, 0x65, 0x63, 0x74, 0x00,
	0x01, 0x00, 0x03, 0x00, 0x01, 0x00, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x73, 0x72, 0x63, 0x52, 0x65, 0x63, 0x74, 0x00, 0x4D, 0x69, 0x63, 0x72, 0x6F, 0x73, 0x6F, 0x66,
	0x74, 0x20, 0x28, 0x52, 0x29, 0x20, 0x48, 0x4C, 0x53, 0x4C, 0x20, 0x53, 0x68, 0x61, 0x64, 0x65,
	0x72, 0x20, 0x43, 0x6F, 0x6D, 0x70, 0x69, 0x6C, 0x65, 0x72, 0x20, 0x31, 0x30, 0x2E, 0x31, 0x00,
	0x49, 0x53, 0x47, 0x4E, 0x2C, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x08, 0x00, 0x00, 0x00,
	0x20, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x06, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x01, 0x01, 0x00, 0x00, 0x53, 0x56, 0x5F, 0x56, 0x65, 0x72, 0x74, 0x65,
	0x78, 0x49, 0x44, 0x00, 0x4F, 0x53, 0x47, 0x4E, 0x50, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
	0x08, 0x00, 0x00, 0x00, 0x38, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x0F, 0x00, 0x00, 0x00, 0x44, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x03, 0x0C, 0x00, 0x00, 0x53, 0x56, 0x5F, 0x50, 0x4F, 0x53, 0x49, 0x54, 0x49, 0x4F, 0x4E, 0x00,
	0x54, 0x45, 0x58, 0x43, 0x4F, 0x4F, 0x52, 0x44, 0x00, 0xAB, 0xAB, 0xAB, 0x53, 0x48, 0x44, 0x52,
	0x14, 0x01, 0x00, 0x00, 0x40, 0x00, 0x01, 0x00, 0x45, 0x00, 0x00, 0x00, 0x59, 0x00, 0x00, 0x04,
	0x46, 0x8E, 0x20, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x60, 0x00, 0x00, 0x04,
	0x12, 0x10, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x06, 0x00, 0x00, 0x00, 0x67, 0x00, 0x00, 0x04,
	0xF2, 0x20, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x65, 0x00, 0x00, 0x03,
	0x32, 0x20, 0x10, 0x00, 0x01, 0x00, 0x00, 0x00, 0x68, 0x00, 0x00, 0x02, 0x01, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x00, 0x07, 0x12, 0x00, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x0A, 0x10, 0x10, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x01, 0x40, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x55, 0x00, 0x00, 0x07,
	0x42, 0x00, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x0A, 0x10, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x40, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x56, 0x00, 0x00, 0x05, 0x32, 0x00, 0x10, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x86, 0x00, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x32, 0x00, 0x00, 0x0B,
	0x32, 0x20, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46, 0x00, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00,
	0xE6, 0x8A, 0x20, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46, 0x80, 0x20, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x32, 0x00, 0x00, 0x0B, 0x32, 0x20, 0x10, 0x00,
	0x01, 0x00, 0x00, 0x00, 0x46, 0x00, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0xE6, 0x8A, 0x20, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x46, 0x80, 0x20, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x00, 0x00, 0x36, 0x00, 0x00, 0x08, 0xC2, 0x20, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x02, 0x40, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x80, 0x3F, 0x3E, 0x00, 0x00, 0x01, 0x53, 0x54, 0x41, 0x54, 0x74, 0x00, 0x00, 0x00,
	0x07, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00,
	0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00,
}

// HLSL source:
//   Texture2D tex0 : register(t0); SamplerState samp0 : register(s0);
//   float4 main(float4 pos : SV_POSITION, float2 uv : TEXCOORD0) : SV_TARGET {
//       return float4(tex0.Sample(samp0, uv).rgb, 1.0);
//   }
var dxbcQuadPSOpaque = []byte{ // 624 bytes
	0x44, 0x58, 0x42, 0x43, 0x9F, 0x48, 0x62, 0x89, 0xE7, 0xE9, 0xE6, 0x60, 0xCB, 0xF9, 0x33, 0xEA,
	0xC1, 0xCB, 0x2B, 0xBB, 0x01, 0x00, 0x00, 0x00, 0x70, 0x02, 0x00, 0x00, 0x05, 0x00, 0x00, 0x00,
	0x34, 0x00, 0x00, 0x00, 0xCC, 0x00, 0x00, 0x00, 0x24, 0x01, 0x00, 0x00, 0x58, 0x01, 0x00, 0x00,
	0xF4, 0x01, 0x00, 0x00, 0x52, 0x44, 0x45, 0x46, 0x90, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x1C, 0x00, 0x00, 0x00, 0x00, 0x04, 0xFF, 0xFF,
	0x00, 0x81, 0x00, 0x00, 0x67, 0x00, 0x00, 0x00, 0x5C, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x62, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
	0x05, 0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00, 0xFF, 0xFF, 0xFF, 0xFF, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x00, 0x00, 0x0D, 0x00, 0x00, 0x00, 0x73, 0x61, 0x6D, 0x70, 0x30, 0x00, 0x74, 0x65,
	0x78, 0x30, 0x00, 0x4D, 0x69, 0x63, 0x72, 0x6F, 0x73, 0x6F, 0x66, 0x74, 0x20, 0x28, 0x52, 0x29,
	0x20, 0x48, 0x4C, 0x53, 0x4C, 0x20, 0x53, 0x68, 0x61, 0x64, 0x65, 0x72, 0x20, 0x43, 0x6F, 0x6D,
	0x70, 0x69, 0x6C, 0x65, 0x72, 0x20, 0x31, 0x30, 0x2E, 0x31, 0x00, 0xAB, 0x49, 0x53, 0x47, 0x4E,
	0x50, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x08, 0x00, 0x00, 0x00, 0x38, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x0F, 0x00, 0x00, 0x00, 0x44, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x03, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x03, 0x03, 0x00, 0x00, 0x53, 0x56, 0x5F, 0x50,
	0x4F, 0x53, 0x49, 0x54, 0x49, 0x4F, 0x4E, 0x00, 0x54, 0x45, 0x58, 0x43, 0x4F, 0x4F, 0x52, 0x44,
	0x00, 0xAB, 0xAB, 0xAB, 0x4F, 0x53, 0x47, 0x4E, 0x2C, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x08, 0x00, 0x00, 0x00, 0x20, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x0F, 0x00, 0x00, 0x00, 0x53, 0x56, 0x5F, 0x54,
	0x41, 0x52, 0x47, 0x45, 0x54, 0x00, 0xAB, 0xAB, 0x53, 0x48, 0x44, 0x52, 0x94, 0x00, 0x00, 0x00,
	0x40, 0x00, 0x00, 0x00, 0x25, 0x00, 0x00, 0x00, 0x5A, 0x00, 0x00, 0x03, 0x00, 0x60, 0x10, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x58, 0x18, 0x00, 0x04, 0x00, 0x70, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x55, 0x55, 0x00, 0x00, 0x62, 0x10, 0x00, 0x03, 0x32, 0x10, 0x10, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x65, 0x00, 0x00, 0x03, 0xF2, 0x20, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x68, 0x00, 0x00, 0x02,
	0x01, 0x00, 0x00, 0x00, 0x45, 0x00, 0x00, 0x09, 0xF2, 0x00, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x46, 0x10, 0x10, 0x00, 0x01, 0x00, 0x00, 0x00, 0x46, 0x7E, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x60, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x36, 0x00, 0x00, 0x05, 0x72, 0x20, 0x10, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x46, 0x02, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x36, 0x00, 0x00, 0x05,
	0x82, 0x20, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x40, 0x00, 0x00, 0x00, 0x00, 0x80, 0x3F,
	0x3E, 0x00, 0x00, 0x01, 0x53, 0x54, 0x41, 0x54, 0x74, 0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
}

// HLSL source:
//   Texture2D tex0 : register(t0); SamplerState samp0 : register(s0);
//   float4 main(float4 pos : SV_POSITION, float2 uv : TEXCOORD0) : SV_TARGET {
//       return tex0.Sample(samp0, uv);
//   }
var dxbcQuadPSAlpha = []byte{ // 576 bytes
	0x44, 0x58, 0x42, 0x43, 0xF3, 0x11, 0x23, 0xB2, 0x86, 0xCF, 0x6D, 0x75, 0xE6, 0xF5, 0x78, 0xDB,
	0xF7, 0xA7, 0xBD, 0x7B, 0x01, 0x00, 0x00, 0x00, 0x40, 0x02, 0x00, 0x00, 0x05, 0x00, 0x00, 0x00,
	0x34, 0x00, 0x00, 0x00, 0xCC, 0x00, 0x00, 0x00, 0x24, 0x01, 0x00, 0x00, 0x58, 0x01, 0x00, 0x00,
	0xC4, 0x01, 0x00, 0x00, 0x52, 0x44, 0x45, 0x46, 0x90, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x1C, 0x00, 0x00, 0x00, 0x00, 0x04, 0xFF, 0xFF,
	0x00, 0x81, 0x00, 0x00, 0x67, 0x00, 0x00, 0x00, 0x5C, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x62, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
	0x05, 0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00, 0xFF, 0xFF, 0xFF, 0xFF, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x00, 0x00, 0x0D, 0x00, 0x00, 0x00, 0x73, 0x61, 0x6D, 0x70, 0x30, 0x00, 0x74, 0x65,
	0x78, 0x30, 0x00, 0x4D, 0x69, 0x63, 0x72, 0x6F, 0x73, 0x6F, 0x66, 0x74, 0x20, 0x28, 0x52, 0x29,
	0x20, 0x48, 0x4C, 0x53, 0x4C, 0x20, 0x53, 0x68, 0x61, 0x64, 0x65, 0x72, 0x20, 0x43, 0x6F, 0x6D,
	0x70, 0x69, 0x6C, 0x65, 0x72, 0x20, 0x31, 0x30, 0x2E, 0x31, 0x00, 0xAB, 0x49, 0x53, 0x47, 0x4E,
	0x50, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x08, 0x00, 0x00, 0x00, 0x38, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x0F, 0x00, 0x00, 0x00, 0x44, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x03, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x03, 0x03, 0x00, 0x00, 0x53, 0x56, 0x5F, 0x50,
	0x4F, 0x53, 0x49, 0x54, 0x49, 0x4F, 0x4E, 0x00, 0x54, 0x45, 0x58, 0x43, 0x4F, 0x4F, 0x52, 0x44,
	0x00, 0xAB, 0xAB, 0xAB, 0x4F, 0x53, 0x47, 0x4E, 0x2C, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x08, 0x00, 0x00, 0x00, 0x20, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x0F, 0x00, 0x00, 0x00, 0x53, 0x56, 0x5F, 0x54,
	0x41, 0x52, 0x47, 0x45, 0x54, 0x00, 0xAB, 0xAB, 0x53, 0x48, 0x44, 0x52, 0x64, 0x00, 0x00, 0x00,
	0x40, 0x00, 0x00, 0x00, 0x19, 0x00, 0x00, 0x00, 0x5A, 0x00, 0x00, 0x03, 0x00, 0x60, 0x10, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x58, 0x18, 0x00, 0x04, 0x00, 0x70, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x55, 0x55, 0x00, 0x00, 0x62, 0x10, 0x00, 0x03, 0x32, 0x10, 0x10, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x65, 0x00, 0x00, 0x03, 0xF2, 0x20, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x45, 0x00, 0x00, 0x09,
	0xF2, 0x20, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46, 0x10, 0x10, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x46, 0x7E, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x60, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x3E, 0x00, 0x00, 0x01, 0x53, 0x54, 0x41, 0x54, 0x74, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
}

type dxgiSwapChainDesc1 struct {
	Width       uint32
	Height      uint32
	Format      uint32
	Stereo      int32
	SampleDesc  dxgiSampleDesc
	BufferUsage uint32
	BufferCount uint32
	Scaling     uint32
	SwapEffect  uint32
	AlphaMode   uint32
	Flags       uint32
}

type d3d11BufferDesc struct {
	ByteWidth           uint32
	Usage               uint32
	BindFlags           uint32
	CPUAccessFlags      uint32
	MiscFlags           uint32
	StructureByteStride uint32
}

type d3d11SamplerDesc struct {
	Filter         uint32
	AddressU       uint32
	AddressV       uint32
	AddressW       uint32
	MipLODBias     float32
	MaxAnisotropy  uint32
	ComparisonFunc uint32
	BorderColor    [4]float32
	MinLOD         float32
	MaxLOD         float32
}

type d3d11RasterizerDesc struct {
	FillMode              uint32
	CullMode              uint32
	FrontCounterClockwise int32
	DepthBias             int32
	DepthBiasClamp        float32
	SlopeScaledDepthBias  float32
	DepthClipEnable       int32
	ScissorEnable         int32
	MultisampleEnable     int32
	AntialiasedLineEnable int32
}

type d3d11RenderTargetBlendDesc struct {
	BlendEnable           int32
	SrcBlend              uint32
	DestBlend             uint32
	BlendOp               uint32
	SrcBlendAlpha         uint32
	DestBlendAlpha        uint32
	BlendOpAlpha          uint32
	RenderTargetWriteMask uint8
	_                     [3]byte
}

type d3d11BlendDesc struct {
	AlphaToCoverageEnable  int32
	IndependentBlendEnable int32
	RenderTarget           [8]d3d11RenderTargetBlendDesc
}

type d3d11Viewport struct {
	TopLeftX float32
	TopLeftY float32
	Width    float32
	Height   float32
	MinDepth float32
	MaxDepth float32
}

type d3d11QuadCB struct {
	DstRect [4]float32
	SrcRect [4]float32
}

type gpuStaticTex struct {
	tex uintptr
	srv uintptr
	w   int
	h   int
	seq uint64
}

func (g *gpuStaticTex) release() {
	if g.srv != 0 {
		wgcRelease(g.srv)
		g.srv = 0
	}
	if g.tex != 0 {
		wgcRelease(g.tex)
		g.tex = 0
	}
	g.w = 0
	g.h = 0
	g.seq = 0
}

type gpuOverlayFrame struct {
	Visible bool
	Seq     uint64
	W       int
	H       int
	BGRA    []byte
}

type gpuCursorState struct {
	Shown   bool
	TipX    int
	TipY    int
	HCursor uintptr
	Scale   float64
}

type gpuCursorKey struct {
	hCursor uintptr
	drawW   int
	drawH   int
}

type d3d11CanvasRenderer struct {
	d3dDevice uintptr
	d3dCtx    uintptr
	hwnd      uintptr

	swapChain     uintptr
	rtv           uintptr
	swapW         int
	swapH         int
	compatCapture bool
	swapEffect    uint32
	bufferCount   uint32
	swapFlags     uint32

	vs          uintptr
	psOpaque    uintptr
	psAlpha     uintptr
	cbQuad      uintptr
	sampler     uintptr
	rasterizer  uintptr
	blendPremul uintptr

	// VRAM-resident copy of the latest WGC captured game texture (zero CPU staging/readback).
	gameTex      uintptr
	gameSRV      uintptr
	gameTexW     uint32
	gameTexH     uint32
	gameContentW int
	gameContentH int
	hasGameFrame bool

	// Low-frequency static GPU textures updated ONLY when payload/text/cursor shape changes.
	playmodTex  gpuStaticTex
	pvpTex      gpuStaticTex
	statusTex   gpuStaticTex
	statusText  string
	cursorTex   gpuStaticTex
	cursorKey   gpuCursorKey
	cursorHotX  int
	cursorHotY  int
	cursorReady bool

	// Cached system cursor metrics & reusable scratch structs (0 heap allocations per RenderAndPresent).
	sysCursorW int
	sysCursorH int
	vp         d3d11Viewport
	clearCol   [4]float32
	quadCB     d3d11QuadCB
	tmpSRV     uintptr
	nullSRV    uintptr
}

func newD3D11CanvasRenderer(d3dDevice, d3dCtx, hwnd uintptr, initW, initH int, compatCapture bool) (*d3d11CanvasRenderer, error) {
	if d3dDevice == 0 || d3dCtx == 0 || hwnd == 0 {
		return nil, errors.New("invalid D3D11 device/hwnd for canvas renderer")
	}
	if initW <= 0 || initH <= 0 {
		initW, initH = 1000, 600
	}
	r := &d3d11CanvasRenderer{
		d3dDevice:     d3dDevice,
		d3dCtx:        d3dCtx,
		hwnd:          hwnd,
		compatCapture: compatCapture,
	}
	if err := r.initPipeline(); err != nil {
		r.Close()
		return nil, err
	}
	if err := r.initSwapChain(initW, initH); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func (r *d3d11CanvasRenderer) initPipeline() error {
	// 1. Vertex & Pixel shaders
	hr := wgcComCall(r.d3dDevice, 12, uintptr(unsafe.Pointer(&dxbcQuadVS[0])), uintptr(len(dxbcQuadVS)), 0, uintptr(unsafe.Pointer(&r.vs)))
	if !wgcHRSucceeded(hr) || r.vs == 0 {
		return fmt.Errorf("CreateVertexShader failed: 0x%08X", uint32(hr))
	}
	hr = wgcComCall(r.d3dDevice, 15, uintptr(unsafe.Pointer(&dxbcQuadPSOpaque[0])), uintptr(len(dxbcQuadPSOpaque)), 0, uintptr(unsafe.Pointer(&r.psOpaque)))
	if !wgcHRSucceeded(hr) || r.psOpaque == 0 {
		return fmt.Errorf("CreatePixelShader(opaque) failed: 0x%08X", uint32(hr))
	}
	hr = wgcComCall(r.d3dDevice, 15, uintptr(unsafe.Pointer(&dxbcQuadPSAlpha[0])), uintptr(len(dxbcQuadPSAlpha)), 0, uintptr(unsafe.Pointer(&r.psAlpha)))
	if !wgcHRSucceeded(hr) || r.psAlpha == 0 {
		return fmt.Errorf("CreatePixelShader(alpha) failed: 0x%08X", uint32(hr))
	}

	// 2. 32-byte Constant Buffer for quad NDC dstRect + UV srcRect
	cbDesc := d3d11BufferDesc{
		ByteWidth: uint32(unsafe.Sizeof(d3d11QuadCB{})),
		Usage:     d3d11UsageDefault,
		BindFlags: d3d11BindConstantBuffer,
	}
	hr = wgcComCall(r.d3dDevice, 3, uintptr(unsafe.Pointer(&cbDesc)), 0, uintptr(unsafe.Pointer(&r.cbQuad)))
	if !wgcHRSucceeded(hr) || r.cbQuad == 0 {
		return fmt.Errorf("CreateBuffer(QuadCB) failed: 0x%08X", uint32(hr))
	}

	// 3. Linear Clamp Sampler
	sampDesc := d3d11SamplerDesc{
		Filter:         d3d11FilterLinear,
		AddressU:       d3d11TextureAddressClamp,
		AddressV:       d3d11TextureAddressClamp,
		AddressW:       d3d11TextureAddressClamp,
		MaxAnisotropy:  1,
		ComparisonFunc: d3d11ComparisonNever,
		MinLOD:         0,
		MaxLOD:         math.MaxFloat32,
	}
	hr = wgcComCall(r.d3dDevice, 23, uintptr(unsafe.Pointer(&sampDesc)), uintptr(unsafe.Pointer(&r.sampler)))
	if !wgcHRSucceeded(hr) || r.sampler == 0 {
		return fmt.Errorf("CreateSamplerState failed: 0x%08X", uint32(hr))
	}

	// 4. Rasterizer (solid, no culling)
	rastDesc := d3d11RasterizerDesc{
		FillMode:        d3d11FillSolid,
		CullMode:        d3d11CullNone,
		DepthClipEnable: 1,
	}
	hr = wgcComCall(r.d3dDevice, 22, uintptr(unsafe.Pointer(&rastDesc)), uintptr(unsafe.Pointer(&r.rasterizer)))
	if !wgcHRSucceeded(hr) || r.rasterizer == 0 {
		return fmt.Errorf("CreateRasterizerState failed: 0x%08X", uint32(hr))
	}

	// 5. Premultiplied-alpha SrcOver Blend State: out = src*1 + dst*(1 - src.a)
	var blendDesc d3d11BlendDesc
	blendDesc.RenderTarget[0] = d3d11RenderTargetBlendDesc{
		BlendEnable:           1,
		SrcBlend:              d3d11BlendOne,
		DestBlend:             d3d11BlendInvSrcAlpha,
		BlendOp:               d3d11BlendOpAdd,
		SrcBlendAlpha:         d3d11BlendOne,
		DestBlendAlpha:        d3d11BlendInvSrcAlpha,
		BlendOpAlpha:          d3d11BlendOpAdd,
		RenderTargetWriteMask: d3d11ColorWriteEnableAll,
	}
	hr = wgcComCall(r.d3dDevice, 20, uintptr(unsafe.Pointer(&blendDesc)), uintptr(unsafe.Pointer(&r.blendPremul)))
	if !wgcHRSucceeded(hr) || r.blendPremul == 0 {
		return fmt.Errorf("CreateBlendState failed: 0x%08X", uint32(hr))
	}
	return nil
}

// sanitizeSwapChainFlags removes Flip-model-only flags (such as ALLOW_TEARING)
// when creating or resizing a legacy BitBlt-compatible (DISCARD/SEQUENTIAL) swap chain.
func sanitizeSwapChainFlags(flags, swapEffect uint32) uint32 {
	if swapEffect == dxgiSwapEffectDiscard || swapEffect == dxgiSwapEffectSeq {
		return flags &^ dxgiSwapChainFlagFlipOnlyMask
	}
	return flags
}

func (r *d3d11CanvasRenderer) initSwapChain(w, h int) error {
	var dxgiDev uintptr
	hr := wgcComCall(r.d3dDevice, 0, uintptr(unsafe.Pointer(&iidIDXGIDevice)), uintptr(unsafe.Pointer(&dxgiDev)))
	if !wgcHRSucceeded(hr) || dxgiDev == 0 {
		return fmt.Errorf("QI(IDXGIDevice) failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(dxgiDev)

	var adapter uintptr
	hr = wgcComCall(dxgiDev, 7, uintptr(unsafe.Pointer(&adapter))) // IDXGIDevice::GetAdapter
	if !wgcHRSucceeded(hr) || adapter == 0 {
		return fmt.Errorf("IDXGIDevice::GetAdapter failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(adapter)

	var factory2 uintptr
	hr = wgcComCall(adapter, 6, uintptr(unsafe.Pointer(&iidIDXGIFactory2)), uintptr(unsafe.Pointer(&factory2))) // IDXGIObject::GetParent
	if !wgcHRSucceeded(hr) || factory2 == 0 {
		return fmt.Errorf("IDXGIAdapter::GetParent(IDXGIFactory2) failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(factory2)

	type swapVariant struct {
		effect      uint32
		bufferCount uint32
		alphaMode   uint32
		flags       uint32
	}
	var candidates []swapVariant
	if r.compatCapture {
		candidates = []swapVariant{
			{
				effect:      dxgiSwapEffectDiscard,
				bufferCount: 1,
				alphaMode:   dxgiAlphaModeUnspecified,
				flags:       sanitizeSwapChainFlags(0, dxgiSwapEffectDiscard),
			},
		}
	} else {
		candidates = []swapVariant{
			{effect: dxgiSwapEffectFlipDiscard, bufferCount: 2, alphaMode: dxgiAlphaModeIgnore, flags: 0},
			{effect: dxgiSwapEffectFlipSeq, bufferCount: 2, alphaMode: dxgiAlphaModeIgnore, flags: 0},
			{effect: dxgiSwapEffectDiscard, bufferCount: 1, alphaMode: dxgiAlphaModeUnspecified, flags: 0},
		}
	}

	var lastHR uintptr
	for _, cand := range candidates {
		flags := sanitizeSwapChainFlags(cand.flags, cand.effect)
		desc := dxgiSwapChainDesc1{
			Width:       uint32(w),
			Height:      uint32(h),
			Format:      dxgiFormatB8G8R8A8Unorm,
			SampleDesc:  dxgiSampleDesc{Count: 1, Quality: 0},
			BufferUsage: dxgiUsageRenderTargetOutput,
			BufferCount: cand.bufferCount,
			Scaling:     dxgiScalingStretch,
			SwapEffect:  cand.effect,
			AlphaMode:   cand.alphaMode,
			Flags:       flags,
		}
		var sc uintptr
		hr = wgcComCall(
			factory2,
			15, // IDXGIFactory2::CreateSwapChainForHwnd
			r.d3dDevice,
			r.hwnd,
			uintptr(unsafe.Pointer(&desc)),
			0,
			0,
			uintptr(unsafe.Pointer(&sc)),
		)
		if wgcHRSucceeded(hr) && sc != 0 {
			r.swapChain = sc
			r.swapEffect = cand.effect
			r.bufferCount = cand.bufferCount
			r.swapFlags = flags
			break
		}
		lastHR = hr
	}
	if r.swapChain == 0 {
		return fmt.Errorf("CreateSwapChainForHwnd(%dx%d compat=%v) failed: 0x%08X", w, h, r.compatCapture, uint32(lastHR))
	}

	// Disable DXGI automatic Alt+Enter fullscreen takeover.
	wgcComCall(factory2, 8, r.hwnd, dxgiMWANoAltEnter)

	r.swapW = w
	r.swapH = h
	return r.createBackBufferRTV()
}

// ReconfigureCompat rebuilds the SwapChain in-place when compatCapture toggles at runtime,
// preserving cached GPU game/overlay textures without dropping the active WGC session.
func (r *d3d11CanvasRenderer) ReconfigureCompat(w, h int, compatCapture bool) error {
	if r == nil || r.d3dDevice == 0 || r.hwnd == 0 {
		return nil
	}
	if r.swapChain != 0 && r.compatCapture == compatCapture {
		return nil
	}
	if w <= 0 || h <= 0 {
		w, h = r.swapW, r.swapH
	}
	if w <= 0 || h <= 0 {
		w, h = 1000, 600
	}
	if r.d3dCtx != 0 {
		wgcComCall(r.d3dCtx, 33, 0, 0, 0) // OMSetRenderTargets(0, NULL, NULL)
	}
	if r.rtv != 0 {
		wgcRelease(r.rtv)
		r.rtv = 0
	}
	if r.swapChain != 0 {
		wgcRelease(r.swapChain)
		r.swapChain = 0
	}
	r.compatCapture = compatCapture
	return r.initSwapChain(w, h)
}

func (r *d3d11CanvasRenderer) createBackBufferRTV() error {
	if r.rtv != 0 {
		wgcRelease(r.rtv)
		r.rtv = 0
	}
	var backBuf uintptr
	hr := wgcComCall(r.swapChain, 9, 0, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&backBuf))) // IDXGISwapChain::GetBuffer
	if !wgcHRSucceeded(hr) || backBuf == 0 {
		return fmt.Errorf("IDXGISwapChain::GetBuffer failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(backBuf)

	hr = wgcComCall(r.d3dDevice, 9, backBuf, 0, uintptr(unsafe.Pointer(&r.rtv))) // ID3D11Device::CreateRenderTargetView
	if !wgcHRSucceeded(hr) || r.rtv == 0 {
		return fmt.Errorf("CreateRenderTargetView failed: 0x%08X", uint32(hr))
	}
	return nil
}

func (r *d3d11CanvasRenderer) Resize(w, h int) error {
	if r == nil || r.swapChain == 0 || w <= 0 || h <= 0 {
		return nil
	}
	if w == r.swapW && h == r.swapH && r.rtv != 0 {
		return nil
	}
	wgcComCall(r.d3dCtx, 33, 0, 0, 0) // OMSetRenderTargets(0, NULL, NULL)
	if r.rtv != 0 {
		wgcRelease(r.rtv)
		r.rtv = 0
	}
	resizeFlags := sanitizeSwapChainFlags(r.swapFlags, r.swapEffect)
	hr := wgcComCall(r.swapChain, 13, 0, uintptr(uint32(w)), uintptr(uint32(h)), dxgiFormatB8G8R8A8Unorm, uintptr(resizeFlags)) // ResizeBuffers
	if !wgcHRSucceeded(hr) {
		return fmt.Errorf("IDXGISwapChain::ResizeBuffers(%dx%d) failed: 0x%08X", w, h, uint32(hr))
	}
	r.swapW = w
	r.swapH = h
	return r.createBackBufferRTV()
}

func (r *d3d11CanvasRenderer) releaseGameTexture() {
	if r.gameSRV != 0 {
		wgcRelease(r.gameSRV)
		r.gameSRV = 0
	}
	if r.gameTex != 0 {
		wgcRelease(r.gameTex)
		r.gameTex = 0
	}
	r.gameTexW = 0
	r.gameTexH = 0
	r.gameContentW = 0
	r.gameContentH = 0
	r.hasGameFrame = false
}

// ClearGameFrame marks the cached VRAM game texture inactive (e.g. when no game session is active).
func (r *d3d11CanvasRenderer) ClearGameFrame() {
	if r == nil {
		return
	}
	r.hasGameFrame = false
	r.gameContentW = 0
	r.gameContentH = 0
}

// UpdateGameTexture copies a WGC ID3D11Texture2D purely inside VRAM (CopyResource) into a persistent
// DEFAULT+SHADER_RESOURCE texture so the WGC frame pool buffer can be released immediately and
// subsequent cursor/overlay repaints re-composite directly from VRAM with zero CPU readback.
func (r *d3d11CanvasRenderer) UpdateGameTexture(srcTex uintptr, texW, texH uint32, contentW, contentH int) error {
	if r == nil || r.d3dDevice == 0 || r.d3dCtx == 0 || srcTex == 0 || texW == 0 || texH == 0 {
		return nil
	}
	if r.gameTex == 0 || r.gameSRV == 0 || r.gameTexW != texW || r.gameTexH != texH {
		r.releaseGameTexture()
		desc := d3d11Texture2DDesc{
			Width:          texW,
			Height:         texH,
			MipLevels:      1,
			ArraySize:      1,
			Format:         dxgiFormatB8G8R8A8Unorm,
			SampleDesc:     dxgiSampleDesc{Count: 1, Quality: 0},
			Usage:          d3d11UsageDefault,
			BindFlags:      d3d11BindShaderResource,
			CPUAccessFlags: 0,
			MiscFlags:      0,
		}
		var tex uintptr
		hr := wgcComCall(r.d3dDevice, 5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&tex)))
		if !wgcHRSucceeded(hr) || tex == 0 {
			return fmt.Errorf("CreateTexture2D(game %dx%d) failed: 0x%08X", texW, texH, uint32(hr))
		}
		var srv uintptr
		hr = wgcComCall(r.d3dDevice, 7, tex, 0, uintptr(unsafe.Pointer(&srv)))
		if !wgcHRSucceeded(hr) || srv == 0 {
			wgcRelease(tex)
			return fmt.Errorf("CreateShaderResourceView(game) failed: 0x%08X", uint32(hr))
		}
		r.gameTex = tex
		r.gameSRV = srv
		r.gameTexW = texW
		r.gameTexH = texH
	}
	wgcComCall2(r.d3dCtx, 47, r.gameTex, srcTex) // ID3D11DeviceContext::CopyResource (VRAM -> VRAM async)
	if contentW <= 0 || contentW > int(texW) {
		contentW = int(texW)
	}
	if contentH <= 0 || contentH > int(texH) {
		contentH = int(texH)
	}
	r.gameContentW = contentW
	r.gameContentH = contentH
	r.hasGameFrame = true
	return nil
}

func (r *d3d11CanvasRenderer) uploadStaticBGRA(dst *gpuStaticTex, bgra []byte, w, h int, seq uint64) bool {
	if r == nil || r.d3dDevice == 0 || r.d3dCtx == 0 || w <= 0 || h <= 0 || len(bgra) < w*h*4 {
		return false
	}
	if dst.tex != 0 && dst.srv != 0 && dst.w == w && dst.h == h && dst.seq == seq && seq != 0 {
		return true
	}
	if dst.tex == 0 || dst.srv == 0 || dst.w != w || dst.h != h {
		dst.release()
		desc := d3d11Texture2DDesc{
			Width:      uint32(w),
			Height:     uint32(h),
			MipLevels:  1,
			ArraySize:  1,
			Format:     dxgiFormatB8G8R8A8Unorm,
			SampleDesc: dxgiSampleDesc{Count: 1, Quality: 0},
			Usage:      d3d11UsageDefault,
			BindFlags:  d3d11BindShaderResource,
		}
		var tex uintptr
		hr := wgcComCall(r.d3dDevice, 5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&tex)))
		if !wgcHRSucceeded(hr) || tex == 0 {
			return false
		}
		var srv uintptr
		hr = wgcComCall(r.d3dDevice, 7, tex, 0, uintptr(unsafe.Pointer(&srv)))
		if !wgcHRSucceeded(hr) || srv == 0 {
			wgcRelease(tex)
			return false
		}
		dst.tex = tex
		dst.srv = srv
		dst.w = w
		dst.h = h
	}
	wgcComCall(r.d3dCtx, 48, dst.tex, 0, 0, uintptr(unsafe.Pointer(&bgra[0])), uintptr(uint32(w*4)), 0) // UpdateSubresource
	dst.seq = seq
	return true
}

func (r *d3d11CanvasRenderer) ensureStatusTexture(w, h int, statusText string) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	if r.statusTex.srv != 0 && r.statusTex.w == w && r.statusTex.h == h && r.statusText == statusText {
		return true
	}
	pix := rasterizeCanvasStatusBGRA(w, h, getDPI(r.hwnd), statusText)
	if len(pix) < w*h*4 {
		return false
	}
	nextSeq := r.statusTex.seq + 1
	if !r.uploadStaticBGRA(&r.statusTex, pix, w, h, nextSeq) {
		return false
	}
	r.statusText = statusText
	return true
}

func (r *d3d11CanvasRenderer) ensureCursorTexture(hCursor uintptr, scale float64, drawer *liveCursorDrawer) (drawW, drawH, hotX, hotY int, ok bool) {
	if scale < 0.65 {
		scale = 0.65
	} else if scale > 2.0 {
		scale = 2.0
	}
	if r.sysCursorW <= 0 || r.sysCursorH <= 0 {
		baseW, _, _ := procGetSystemMetricsLC.Call(smCxCursorMetric)
		baseH, _, _ := procGetSystemMetricsLC.Call(smCyCursorMetric)
		if baseW == 0 {
			baseW = 32
		}
		if baseH == 0 {
			baseH = 32
		}
		r.sysCursorW = int(baseW)
		r.sysCursorH = int(baseH)
	}
	baseW := r.sysCursorW
	baseH := r.sysCursorH
	drawW = int(float64(baseW)*scale + 0.5)
	drawH = int(float64(baseH)*scale + 0.5)
	if drawW < 20 {
		drawW = 20
	} else if drawW > 56 {
		drawW = 56
	}
	if drawH < 20 {
		drawH = 20
	} else if drawH > 56 {
		drawH = 56
	}

	key := gpuCursorKey{hCursor: hCursor, drawW: drawW, drawH: drawH}
	if r.cursorReady && r.cursorTex.srv != 0 && r.cursorKey == key {
		return r.cursorTex.w, r.cursorTex.h, r.cursorHotX, r.cursorHotY, true
	}

	var scaledHotX, scaledHotY int
	if hCursor != 0 && drawer != nil {
		hx, hy := drawer.hotspotFor(hCursor)
		scaledHotX = int(float64(hx)*float64(drawW)/float64(baseW) + 0.5)
		scaledHotY = int(float64(hy)*float64(drawH)/float64(baseH) + 0.5)
	}
	pix := rasterizeCursorPremulBGRA(hCursor, drawW, drawH, scale)
	if len(pix) < drawW*drawH*4 {
		return 0, 0, 0, 0, false
	}
	nextSeq := r.cursorTex.seq + 1
	if !r.uploadStaticBGRA(&r.cursorTex, pix, drawW, drawH, nextSeq) {
		return 0, 0, 0, 0, false
	}
	r.cursorKey = key
	r.cursorHotX = scaledHotX
	r.cursorHotY = scaledHotY
	r.cursorReady = true
	return drawW, drawH, scaledHotX, scaledHotY, true
}

func (r *d3d11CanvasRenderer) drawQuad(srv uintptr, ps uintptr, blendState uintptr, canvasW, canvasH int, dstL, dstT, dstR, dstB float32, srcU0, srcV0, srcUW, srcVH float32) {
	if srv == 0 || canvasW <= 0 || canvasH <= 0 {
		return
	}
	invW := 2.0 / float32(canvasW)
	invH := 2.0 / float32(canvasH)
	r.quadCB.DstRect[0] = -1.0 + dstL*invW
	r.quadCB.DstRect[1] = 1.0 - dstT*invH
	r.quadCB.DstRect[2] = (dstR - dstL) * invW
	r.quadCB.DstRect[3] = -(dstB - dstT) * invH
	r.quadCB.SrcRect[0] = srcU0
	r.quadCB.SrcRect[1] = srcV0
	r.quadCB.SrcRect[2] = srcUW
	r.quadCB.SrcRect[3] = srcVH
	r.tmpSRV = srv
	wgcComCall6(r.d3dCtx, 48, r.cbQuad, 0, 0, uintptr(unsafe.Pointer(&r.quadCB)), 0, 0) // UpdateSubresource
	wgcComCall3(r.d3dCtx, 35, blendState, 0, 0xFFFFFFFF)                               // OMSetBlendState
	wgcComCall3(r.d3dCtx, 9, ps, 0, 0)                                                 // PSSetShader
	wgcComCall3(r.d3dCtx, 8, 0, 1, uintptr(unsafe.Pointer(&r.tmpSRV)))                 // PSSetShaderResources
	wgcComCall2(r.d3dCtx, 13, 4, 0)                                                    // Draw(4, 0)
}

func (r *d3d11CanvasRenderer) RenderAndPresent(
	canvasW, canvasH int,
	statusText string,
	playmod gpuOverlayFrame,
	pvp gpuOverlayFrame,
	cur gpuCursorState,
	drawer *liveCursorDrawer,
) error {
	if r == nil || r.swapChain == 0 || canvasW <= 0 || canvasH <= 0 {
		return nil
	}
	if err := r.Resize(canvasW, canvasH); err != nil {
		return err
	}
	if r.rtv == 0 {
		return errors.New("missing SwapChain RTV")
	}

	r.vp = d3d11Viewport{
		Width:    float32(canvasW),
		Height:   float32(canvasH),
		MinDepth: 0,
		MaxDepth: 1,
	}
	hasGame := r.hasGameFrame && r.gameSRV != 0 && r.gameTexW > 0 && r.gameTexH > 0
	var gw, gh int
	var gl, gt, gr, gb float32
	fullCoverOpaque := false
	if hasGame {
		gw, gh = fitExact5x3(canvasW, canvasH)
		gl = float32((canvasW - gw) / 2)
		gt = float32((canvasH - gh) / 2)
		gr = gl + float32(gw)
		gb = gt + float32(gh)
		fullCoverOpaque = (gw == canvasW && gh == canvasH)
	}

	wgcComCall3(r.d3dCtx, 33, 1, uintptr(unsafe.Pointer(&r.rtv)), 0) // OMSetRenderTargets
	wgcComCall2(r.d3dCtx, 44, 1, uintptr(unsafe.Pointer(&r.vp)))     // RSSetViewports
	if !fullCoverOpaque {
		r.clearCol = [4]float32{18.0 / 255.0, 18.0 / 255.0, 20.0 / 255.0, 1.0} // #121214
		wgcComCall2(r.d3dCtx, 50, r.rtv, uintptr(unsafe.Pointer(&r.clearCol[0]))) // ClearRenderTargetView
	}
	wgcComCall1(r.d3dCtx, 17, 0)                                          // IASetInputLayout(NULL)
	wgcComCall1(r.d3dCtx, 24, d3d11PrimitiveTriStrip)                     // IASetPrimitiveTopology
	wgcComCall1(r.d3dCtx, 43, r.rasterizer)                               // RSSetState
	wgcComCall3(r.d3dCtx, 11, r.vs, 0, 0)                                 // VSSetShader
	wgcComCall3(r.d3dCtx, 7, 0, 1, uintptr(unsafe.Pointer(&r.cbQuad)))    // VSSetConstantBuffers
	wgcComCall3(r.d3dCtx, 10, 0, 1, uintptr(unsafe.Pointer(&r.sampler)))  // PSSetSamplers

	if hasGame {
		uScale := float32(r.gameContentW) / float32(r.gameTexW)
		vScale := float32(r.gameContentH) / float32(r.gameTexH)
		if uScale <= 0 || uScale > 1 {
			uScale = 1
		}
		if vScale <= 0 || vScale > 1 {
			vScale = 1
		}

		// Layer 0: Game frame (VRAM -> SwapChain, hardware bilinear filter, opaque alpha=1.0)
		r.drawQuad(r.gameSRV, r.psOpaque, 0, canvasW, canvasH, gl, gt, gr, gb, 0, 0, uScale, vScale)

		// Layer 1: Optional Playmod mask + HUD overlay (premultiplied BGRA, uploaded only on seq/size change)
		if playmod.Visible && len(playmod.BGRA) >= playmod.W*playmod.H*4 && playmod.W > 0 && playmod.H > 0 {
			if r.uploadStaticBGRA(&r.playmodTex, playmod.BGRA, playmod.W, playmod.H, playmod.Seq) {
				r.drawQuad(r.playmodTex.srv, r.psAlpha, r.blendPremul, canvasW, canvasH, gl, gt, gr, gb, 0, 0, 1, 1)
			}
		}

		// Layer 2: Optional PVP HUD overlay (premultiplied BGRA, uploaded only on seq/size change)
		if pvp.Visible && len(pvp.BGRA) >= pvp.W*pvp.H*4 && pvp.W > 0 && pvp.H > 0 {
			if r.uploadStaticBGRA(&r.pvpTex, pvp.BGRA, pvp.W, pvp.H, pvp.Seq) {
				r.drawQuad(r.pvpTex.srv, r.psAlpha, r.blendPremul, canvasW, canvasH, gl, gt, gr, gb, 0, 0, 1, 1)
			}
		}

		// Layer 3: Live OS cursor sprite (VRAM cached per HCURSOR/size; moving mouse updates only 32B CB!)
		if cur.Shown {
			if dw, dh, hx, hy, ok := r.ensureCursorTexture(cur.HCursor, cur.Scale, drawer); ok {
				cl := gl + float32(cur.TipX-hx)
				ct := gt + float32(cur.TipY-hy)
				r.drawQuad(r.cursorTex.srv, r.psAlpha, r.blendPremul, canvasW, canvasH, cl, ct, cl+float32(dw), ct+float32(dh), 0, 0, 1, 1)
			}
		}
	} else {
		if r.ensureStatusTexture(canvasW, canvasH, statusText) {
			r.drawQuad(r.statusTex.srv, r.psOpaque, 0, canvasW, canvasH, 0, 0, float32(canvasW), float32(canvasH), 0, 0, 1, 1)
		}
	}

	r.nullSRV = 0
	wgcComCall3(r.d3dCtx, 8, 0, 1, uintptr(unsafe.Pointer(&r.nullSRV))) // Unbind SRV cleanly

	hr := wgcComCall2(r.swapChain, 8, 0, 0) // IDXGISwapChain::Present(0, 0)
	if !wgcHRSucceeded(hr) {
		return fmt.Errorf("IDXGISwapChain::Present failed: 0x%08X", uint32(hr))
	}
	return nil
}

func (r *d3d11CanvasRenderer) Close() {
	if r == nil {
		return
	}
	if r.d3dCtx != 0 {
		wgcComCall(r.d3dCtx, 33, 0, 0, 0) // OMSetRenderTargets(0, NULL, NULL)
	}
	r.cursorTex.release()
	r.cursorReady = false
	r.statusTex.release()
	r.statusText = ""
	r.pvpTex.release()
	r.playmodTex.release()
	r.releaseGameTexture()

	if r.rtv != 0 {
		wgcRelease(r.rtv)
		r.rtv = 0
	}
	if r.swapChain != 0 {
		wgcRelease(r.swapChain)
		r.swapChain = 0
	}
	if r.blendPremul != 0 {
		wgcRelease(r.blendPremul)
		r.blendPremul = 0
	}
	if r.rasterizer != 0 {
		wgcRelease(r.rasterizer)
		r.rasterizer = 0
	}
	if r.sampler != 0 {
		wgcRelease(r.sampler)
		r.sampler = 0
	}
	if r.cbQuad != 0 {
		wgcRelease(r.cbQuad)
		r.cbQuad = 0
	}
	if r.psAlpha != 0 {
		wgcRelease(r.psAlpha)
		r.psAlpha = 0
	}
	if r.psOpaque != 0 {
		wgcRelease(r.psOpaque)
		r.psOpaque = 0
	}
	if r.vs != 0 {
		wgcRelease(r.vs)
		r.vs = 0
	}
	r.swapW, r.swapH = 0, 0
	r.swapEffect, r.bufferCount, r.swapFlags = 0, 0, 0
}

// rasterizeCursorPremulBGRA renders an HCURSOR (or fallback vector arrow) onto solid black and solid white
// 32bpp DIBs to recover exact per-pixel premultiplied BGRA alpha for both 32-bit Aero alpha cursors
// and legacy 1-bit monochrome AND/XOR cursors (e.g. I-beam). Runs only when HCURSOR/size changes.
func rasterizeCursorPremulBGRA(hCursor uintptr, w, h int, scale float64) []byte {
	if w <= 0 || h <= 0 {
		return nil
	}
	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		return nil
	}
	defer procReleaseDC.Call(0, hdcScreen)

	makeDIB := func(fill byte) (dc, bmp, old uintptr, pix []byte, ok bool) {
		dc, _, _ = procCreateCompatibleDC.Call(hdcScreen)
		if dc == 0 {
			return 0, 0, 0, nil, false
		}
		var bmi bitmapInfo
		bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
		bmi.BmiHeader.BiWidth = int32(w)
		bmi.BmiHeader.BiHeight = -int32(h)
		bmi.BmiHeader.BiPlanes = 1
		bmi.BmiHeader.BiBitCount = 32
		bmi.BmiHeader.BiCompression = biRGB
		var bits unsafe.Pointer
		bmp, _, _ = procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
		if bmp == 0 || bits == nil {
			procDeleteDC.Call(dc)
			return 0, 0, 0, nil, false
		}
		old, _, _ = procSelectObject.Call(dc, bmp)
		pix = unsafe.Slice((*byte)(bits), w*h*4)
		for i := range pix {
			pix[i] = fill
		}
		return dc, bmp, old, pix, true
	}

	bDC, bBmp, bOld, bPix, okB := makeDIB(0x00)
	if !okB {
		return nil
	}
	defer func() {
		procSelectObject.Call(bDC, bOld)
		procDeleteObject.Call(bBmp)
		procDeleteDC.Call(bDC)
	}()

	wDC, wBmp, wOld, wPix, okW := makeDIB(0xFF)
	if !okW {
		return nil
	}
	defer func() {
		procSelectObject.Call(wDC, wOld)
		procDeleteObject.Call(wBmp)
		procDeleteDC.Call(wDC)
	}()

	drawn := false
	if hCursor != 0 {
		ok1, _, _ := procDrawIconExLC.Call(bDC, 0, 0, hCursor, uintptr(int32(w)), uintptr(int32(h)), 0, 0, diNormalFlag)
		ok2, _, _ := procDrawIconExLC.Call(wDC, 0, 0, hCursor, uintptr(int32(w)), uintptr(int32(h)), 0, 0, diNormalFlag)
		drawn = ok1 != 0 && ok2 != 0
	}
	if !drawn {
		drawFallbackVectorCursor(bDC, 0, 0, scale)
		drawFallbackVectorCursor(wDC, 0, 0, scale)
	}

	out := make([]byte, w*h*4)
	for i := 0; i < len(out); i += 4 {
		db := int(wPix[i+0]) - int(bPix[i+0])
		dg := int(wPix[i+1]) - int(bPix[i+1])
		dr := int(wPix[i+2]) - int(bPix[i+2])
		if db < 0 || dg < 0 || dr < 0 {
			// XOR monochrome cursor pixel (e.g. I-beam): render crisp high-contrast bright pixel.
			out[i+0] = 245
			out[i+1] = 245
			out[i+2] = 245
			out[i+3] = 255
			continue
		}
		aB := 255 - db
		aG := 255 - dg
		aR := 255 - dr
		a := aB
		if aG > a {
			a = aG
		}
		if aR > a {
			a = aR
		}
		if a <= 0 {
			continue
		}
		if a > 255 {
			a = 255
		}
		ob := int(bPix[i+0])
		og := int(bPix[i+1])
		or := int(bPix[i+2])
		if ob > a {
			ob = a
		}
		if og > a {
			og = a
		}
		if or > a {
			or = a
		}
		out[i+0] = byte(ob)
		out[i+1] = byte(og)
		out[i+2] = byte(or)
		out[i+3] = byte(a)
	}
	return out
}

// rasterizeCanvasStatusBGRA renders the waiting / error status card into an opaque top-down BGRA slice.
// Called only when status text or canvas dimensions change while no game frame is active.
func rasterizeCanvasStatusBGRA(cw, ch int, dpi uint32, statusText string) []byte {
	if cw <= 0 || ch <= 0 {
		return nil
	}
	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		return nil
	}
	defer procReleaseDC.Call(0, hdcScreen)

	memDC, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if memDC == 0 {
		return nil
	}
	defer procDeleteDC.Call(memDC)

	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(cw)
	bmi.BmiHeader.BiHeight = -int32(ch)
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB
	var bits unsafe.Pointer
	hBmp, _, _ := procCreateDIBSection.Call(memDC, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if hBmp == 0 || bits == nil {
		return nil
	}
	defer procDeleteObject.Call(hBmp)
	oldBmp, _, _ := procSelectObject.Call(memDC, hBmp)
	defer procSelectObject.Call(memDC, oldBmp)

	paintCanvasStatusCardOnDC(memDC, cw, ch, dpi, statusText)

	out := make([]byte, cw*ch*4)
	copy(out, unsafe.Slice((*byte)(bits), len(out)))
	return out
}

func paintCanvasStatusCardOnDC(hdc uintptr, cw, ch int, dpi uint32, statusText string) {
	if hdc == 0 || cw <= 0 || ch <= 0 {
		return
	}
	cr := rect{Right: int32(cw), Bottom: int32(ch)}
	bgBrush, _, _ := procCreateSolidBrush.Call(0x00141212)
	if bgBrush != 0 {
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&cr)), bgBrush)
		procDeleteObject.Call(bgBrush)
	}
	procSetBkMode.Call(hdc, transparentBk)
	fontFace, _ := syscall.UTF16PtrFromString("Microsoft YaHei UI")
	titleH := -scaleDIP(16, dpi)
	subH := -scaleDIP(12, dpi)

	title := "直播画布"
	sub := statusText
	if sub == "" {
		sub = "等待游戏画面就绪 · 请在抖音直播伴侣「游戏进程」或 OBS（WGC 模式）中采集此窗口"
	}

	if hFont, _, _ := procCreateFontW.Call(uintptr(int32(titleH)), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, cleartypeQuality, 0, uintptr(unsafe.Pointer(fontFace))); hFont != 0 {
		oldF, _, _ := procSelectObject.Call(hdc, hFont)
		procSetTextColor.Call(hdc, 0x00EAEAEA)
		tRC := rect{Left: 24, Top: int32(ch/2 - scaleDIP(26, dpi)), Right: int32(cw - 24), Bottom: int32(ch/2)}
		if p, err := syscall.UTF16PtrFromString(title); err == nil {
			procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0), uintptr(unsafe.Pointer(&tRC)), dtCenter|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
		}
		procSelectObject.Call(hdc, oldF)
		procDeleteObject.Call(hFont)
	}
	if hFont, _, _ := procCreateFontW.Call(uintptr(int32(subH)), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, cleartypeQuality, 0, uintptr(unsafe.Pointer(fontFace))); hFont != 0 {
		oldF, _, _ := procSelectObject.Call(hdc, hFont)
		procSetTextColor.Call(hdc, 0x00999999)
		sRC := rect{Left: 32, Top: int32(ch/2 + scaleDIP(6, dpi)), Right: int32(cw - 32), Bottom: int32(ch/2 + scaleDIP(72, dpi))}
		if p, err := syscall.UTF16PtrFromString(sub); err == nil {
			procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0), uintptr(unsafe.Pointer(&sRC)), dtCenter|dtWordBreak|dtNoPrefix)
		}
		procSelectObject.Call(hdc, oldF)
		procDeleteObject.Call(hFont)
	}
}
