// Capture of one window's own pixels on Windows, whatever covers it.
// Windows.Graphics.Capture first (Windows 10 1903+): it gets DirectX and
// borderless games that a screen copy or GDI shows black. PrintWindow with
// PW_RENDERFULLCONTENT (Windows 8.1+) is the fallback. WinRT is loaded at run
// time, so the binary still starts on Windows 7.
package main

/*
#cgo LDFLAGS: -ld3d11 -ldxgi -ldwmapi -lgdi32 -luser32
#define COBJMACROS
#define INITGUID
#include <windows.h>
#include <d3d11.h>
#include <dxgi.h>
#include <roapi.h>
#include <winstring.h>
#include <dwmapi.h>
#include <windows.graphics.capture.h>
#include <windows.graphics.capture.interop.h>
#include <windows.graphics.directx.direct3d11.h>
#include <stdlib.h>
#include <string.h>

#define WGC(x) __x_ABI_CWindows_CGraphics_CCapture_C##x
typedef WGC(IGraphicsCaptureItem) ldItem;
typedef WGC(IDirect3D11CaptureFramePoolStatics2) ldPoolStatics;
typedef WGC(IDirect3D11CaptureFramePool) ldPool;
typedef WGC(IGraphicsCaptureSession) ldSession;
typedef WGC(IGraphicsCaptureSession2) ldSession2;
typedef WGC(IGraphicsCaptureSession3) ldSession3;
typedef WGC(IDirect3D11CaptureFrame) ldFrame;
typedef __x_ABI_CWindows_CGraphics_CDirectX_CDirect3D11_CIDirect3DDevice ldD3DDevice;
typedef __x_ABI_CWindows_CGraphics_CDirectX_CDirect3D11_CIDirect3DSurface ldSurface;
typedef __x_ABI_CWindows_CFoundation_CIClosable ldClosable;

// IDirect3DDxgiInterfaceAccess is not in mingw's headers.
DEFINE_GUID(IID_ldDxgiAccess, 0xa9b3d012, 0x3df2, 0x4ee3, 0xb8,0xd1, 0x86,0x95,0xf4,0x57,0xd3,0xc1);
typedef struct ldDxgiAccess ldDxgiAccess;
typedef struct {
	HRESULT (STDMETHODCALLTYPE *QueryInterface)(ldDxgiAccess *, REFIID, void **);
	ULONG (STDMETHODCALLTYPE *AddRef)(ldDxgiAccess *);
	ULONG (STDMETHODCALLTYPE *Release)(ldDxgiAccess *);
	HRESULT (STDMETHODCALLTYPE *GetInterface)(ldDxgiAccess *, REFIID, void **);
} ldDxgiAccessVtbl;
struct ldDxgiAccess { ldDxgiAccessVtbl *lpVtbl; };

typedef HRESULT (WINAPI *ldRoInit)(RO_INIT_TYPE);
typedef HRESULT (WINAPI *ldRoFactory)(HSTRING, REFIID, void **);
typedef HRESULT (WINAPI *ldStrRef)(PCWSTR, UINT32, HSTRING_HEADER *, HSTRING *);
typedef HRESULT (WINAPI *ldFromDxgi)(IDXGIDevice *, IInspectable **);

// ldH turns a window handle number back into an HWND on the C side, where
// the integer-to-pointer conversion is legal.
static HWND ldH(uintptr_t v) { return (HWND)v; }

#define LD_REL(x) do { if (x) { IUnknown_Release((IUnknown *)(x)); (x) = NULL; } } while (0)

static void ldClose(void *p) {
	ldClosable *c = NULL;
	if (p && SUCCEEDED(IUnknown_QueryInterface((IUnknown *)p, &IID___x_ABI_CWindows_CFoundation_CIClosable, (void **)&c))) {
		__x_ABI_CWindows_CFoundation_CIClosable_Close(c);
		LD_REL(c);
	}
}

static HRESULT ldFactory(ldRoFactory f, ldStrRef ref, const wchar_t *cls, REFIID iid, void **out) {
	HSTRING_HEADER hdr;
	HSTRING s;
	HRESULT hr = ref(cls, (UINT32)wcslen(cls), &hdr, &s);
	return FAILED(hr) ? hr : f(s, iid, out);
}

// ldWGC captures h into *pix (BGRA, w*4 per row, malloc'd). *step names the
// call that failed.
static HRESULT ldWGC(HWND h, unsigned char **pix, int *w, int *hgt, const char **step) {
	HMODULE combase = LoadLibraryW(L"combase.dll"), d3d = LoadLibraryW(L"d3d11.dll");
	ldRoInit roInit = combase ? (ldRoInit)GetProcAddress(combase, "RoInitialize") : NULL;
	ldRoFactory roFactory = combase ? (ldRoFactory)GetProcAddress(combase, "RoGetActivationFactory") : NULL;
	ldStrRef strRef = combase ? (ldStrRef)GetProcAddress(combase, "WindowsCreateStringReference") : NULL;
	ldFromDxgi fromDxgi = d3d ? (ldFromDxgi)GetProcAddress(d3d, "CreateDirect3D11DeviceFromDXGIDevice") : NULL;
	*step = "load WinRT";
	if (!roInit || !roFactory || !strRef || !fromDxgi) return E_NOTIMPL;
	roInit(RO_INIT_MULTITHREADED); // S_FALSE or RPC_E_CHANGED_MODE: already initialized, fine

	HRESULT hr;
	ID3D11Device *dev = NULL;
	ID3D11DeviceContext *ctx = NULL;
	IDXGIDevice *dxgi = NULL;
	IInspectable *insp = NULL;
	ldD3DDevice *rtDev = NULL;
	IGraphicsCaptureItemInterop *interop = NULL;
	ldItem *item = NULL;
	ldPoolStatics *statics = NULL;
	ldPool *pool = NULL;
	ldSession *session = NULL;
	ldSession2 *session2 = NULL;
	ldSession3 *session3 = NULL;
	ldFrame *frame = NULL;
	ldSurface *surface = NULL;
	ldDxgiAccess *access = NULL;
	ID3D11Texture2D *tex = NULL, *staging = NULL;

	*step = "D3D11CreateDevice";
	hr = D3D11CreateDevice(NULL, D3D_DRIVER_TYPE_HARDWARE, NULL, D3D11_CREATE_DEVICE_BGRA_SUPPORT, NULL, 0, D3D11_SDK_VERSION, &dev, NULL, &ctx);
	if (FAILED(hr)) goto done;
	*step = "WinRT device";
	if (FAILED(hr = ID3D11Device_QueryInterface(dev, &IID_IDXGIDevice, (void **)&dxgi))) goto done;
	if (FAILED(hr = fromDxgi(dxgi, &insp))) goto done;
	if (FAILED(hr = IInspectable_QueryInterface(insp, &IID___x_ABI_CWindows_CGraphics_CDirectX_CDirect3D11_CIDirect3DDevice, (void **)&rtDev))) goto done;

	*step = "GraphicsCaptureItem.CreateForWindow";
	if (FAILED(hr = ldFactory(roFactory, strRef, L"Windows.Graphics.Capture.GraphicsCaptureItem", &IID_IGraphicsCaptureItemInterop, (void **)&interop))) goto done;
	if (FAILED(hr = IGraphicsCaptureItemInterop_CreateForWindow(interop, h, &IID___x_ABI_CWindows_CGraphics_CCapture_CIGraphicsCaptureItem, (void **)&item))) goto done;
	__x_ABI_CWindows_CGraphics_CSizeInt32 size;
	if (FAILED(hr = WGC(IGraphicsCaptureItem_get_Size)(item, &size))) goto done;

	*step = "Direct3D11CaptureFramePool.CreateFreeThreaded";
	if (FAILED(hr = ldFactory(roFactory, strRef, L"Windows.Graphics.Capture.Direct3D11CaptureFramePool", &IID___x_ABI_CWindows_CGraphics_CCapture_CIDirect3D11CaptureFramePoolStatics2, (void **)&statics))) goto done;
	if (FAILED(hr = WGC(IDirect3D11CaptureFramePoolStatics2_CreateFreeThreaded)(statics, rtDev, DirectXPixelFormat_B8G8R8A8UIntNormalized, 1, size, &pool))) goto done;
	*step = "CreateCaptureSession";
	if (FAILED(hr = WGC(IDirect3D11CaptureFramePool_CreateCaptureSession)(pool, item, &session))) goto done;
	if (SUCCEEDED(WGC(IGraphicsCaptureSession_QueryInterface)(session, &IID___x_ABI_CWindows_CGraphics_CCapture_CIGraphicsCaptureSession2, (void **)&session2)))
		WGC(IGraphicsCaptureSession2_put_IsCursorCaptureEnabled)(session2, FALSE);
	if (SUCCEEDED(WGC(IGraphicsCaptureSession_QueryInterface)(session, &IID___x_ABI_CWindows_CGraphics_CCapture_CIGraphicsCaptureSession3, (void **)&session3)))
		WGC(IGraphicsCaptureSession3_put_IsBorderRequired)(session3, FALSE); // Windows 11; else a yellow border flashes
	*step = "StartCapture";
	if (FAILED(hr = WGC(IGraphicsCaptureSession_StartCapture)(session))) goto done;

	*step = "TryGetNextFrame";
	for (int i = 0; i < 200 && !frame; i++) { // the first frame arrives within a few ms; a hung window gets 2 s
		if (FAILED(hr = WGC(IDirect3D11CaptureFramePool_TryGetNextFrame)(pool, &frame))) goto done;
		if (!frame) Sleep(10);
	}
	if (!frame) { hr = HRESULT_FROM_WIN32(ERROR_TIMEOUT); goto done; }

	*step = "frame surface";
	if (FAILED(hr = WGC(IDirect3D11CaptureFrame_get_Surface)(frame, &surface))) goto done;
	if (FAILED(hr = IUnknown_QueryInterface((IUnknown *)surface, &IID_ldDxgiAccess, (void **)&access))) goto done;
	if (FAILED(hr = access->lpVtbl->GetInterface(access, &IID_ID3D11Texture2D, (void **)&tex))) goto done;
	D3D11_TEXTURE2D_DESC desc;
	ID3D11Texture2D_GetDesc(tex, &desc);
	desc.Usage = D3D11_USAGE_STAGING;
	desc.BindFlags = 0;
	desc.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
	desc.MiscFlags = 0;
	if (FAILED(hr = ID3D11Device_CreateTexture2D(dev, &desc, NULL, &staging))) goto done;
	ID3D11DeviceContext_CopyResource(ctx, (ID3D11Resource *)staging, (ID3D11Resource *)tex);
	D3D11_MAPPED_SUBRESOURCE m;
	*step = "Map";
	if (FAILED(hr = ID3D11DeviceContext_Map(ctx, (ID3D11Resource *)staging, 0, D3D11_MAP_READ, 0, &m))) goto done;
	// the texture can be larger than the window right now; ContentSize is not
	// needed: size is what the item reported when the pool was made
	int cw = size.Width < (int)desc.Width ? size.Width : (int)desc.Width;
	int ch = size.Height < (int)desc.Height ? size.Height : (int)desc.Height;
	*pix = malloc((size_t)cw * ch * 4);
	for (int y = 0; y < ch; y++) memcpy(*pix + (size_t)y * cw * 4, (unsigned char *)m.pData + (size_t)y * m.RowPitch, (size_t)cw * 4);
	ID3D11DeviceContext_Unmap(ctx, (ID3D11Resource *)staging, 0);
	*w = cw;
	*hgt = ch;
	hr = S_OK;

done:
	LD_REL(staging); LD_REL(tex); LD_REL(access); LD_REL(surface);
	ldClose(frame); LD_REL(frame);
	ldClose(session); LD_REL(session3); LD_REL(session2); LD_REL(session);
	ldClose(pool); LD_REL(pool); LD_REL(statics);
	ldClose(item); LD_REL(item); LD_REL(interop);
	LD_REL(rtDev); LD_REL(insp); LD_REL(dxgi); LD_REL(ctx); LD_REL(dev);
	return hr;
}

// ldPrint renders h with PrintWindow(PW_RENDERFULLCONTENT) into *pix (BGRA)
// and reports the DWM frame's offset inside the window rectangle.
static HRESULT ldPrint(HWND h, unsigned char **pix, int *w, int *hgt, int *offX, int *offY) {
	RECT r, f;
	if (!GetWindowRect(h, &r)) return HRESULT_FROM_WIN32(GetLastError());
	if (FAILED(DwmGetWindowAttribute(h, DWMWA_EXTENDED_FRAME_BOUNDS, &f, sizeof f))) f = r;
	int ww = r.right - r.left, wh = r.bottom - r.top;
	if (ww <= 0 || wh <= 0) return E_INVALIDARG;
	BITMAPINFO bi = {0};
	bi.bmiHeader.biSize = sizeof bi.bmiHeader;
	bi.bmiHeader.biWidth = ww;
	bi.bmiHeader.biHeight = -wh; // top-down
	bi.bmiHeader.biPlanes = 1;
	bi.bmiHeader.biBitCount = 32;
	void *bits = NULL;
	HDC screen = GetDC(NULL), dc = CreateCompatibleDC(screen);
	HBITMAP bmp = CreateDIBSection(screen, &bi, DIB_RGB_COLORS, &bits, NULL, 0);
	HRESULT hr = E_FAIL;
	if (bmp) {
		HGDIOBJ old = SelectObject(dc, bmp);
		if (PrintWindow(h, dc, 2)) { // 2 = PW_RENDERFULLCONTENT
			GdiFlush();
			*pix = malloc((size_t)ww * wh * 4);
			memcpy(*pix, bits, (size_t)ww * wh * 4);
			*w = ww; *hgt = wh;
			*offX = f.left - r.left; *offY = f.top - r.top;
			hr = S_OK;
		} else hr = HRESULT_FROM_WIN32(GetLastError());
		SelectObject(dc, old);
		DeleteObject(bmp);
	}
	DeleteDC(dc);
	ReleaseDC(NULL, screen);
	return hr;
}
*/
import "C"

import (
	"fmt"
	"image"
	"runtime"
	"unsafe"
)

// bgraImage copies a malloc'd BGRA buffer into an RGBA image and frees it.
func bgraImage(pix *C.uchar, w, h C.int) *image.RGBA {
	defer C.free(unsafe.Pointer(pix))
	src := unsafe.Slice((*byte)(unsafe.Pointer(pix)), int(w)*int(h)*4)
	img := image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
	for i := 0; i+3 < len(src); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = src[i+2], src[i+1], src[i], 0xff
	}
	return img
}

// blank: every pixel black, what a failed capture of a GPU window looks like.
func blank(img *image.RGBA) bool {
	for i := 0; i+3 < len(img.Pix); i += 4 {
		if img.Pix[i]|img.Pix[i+1]|img.Pix[i+2] != 0 {
			return false
		}
	}
	return true
}

// captureWindow returns w's own pixels covering w.bounds(), scaled to its size
// in screen units. A black result from one method is retried with the other.
func captureWindow(w windowInfo) (*image.RGBA, error) {
	runtime.LockOSThread() // COM apartment of this thread
	defer runtime.UnlockOSThread()
	h := C.ldH(C.uintptr_t(w.ID))
	var pix *C.uchar
	var cw, ch C.int
	var step *C.char
	var wgcErr error
	var img *image.RGBA
	if hr := C.ldWGC(h, &pix, &cw, &ch, &step); hr == 0 {
		img = bgraImage(pix, cw, ch)
		if !blank(img) {
			return fitRGBA(img, w.W, w.H), nil
		}
	} else {
		wgcErr = fmt.Errorf("Windows.Graphics.Capture: %s: HRESULT %#x", C.GoString(step), uint32(hr))
	}
	var offX, offY C.int
	if hr := C.ldPrint(h, &pix, &cw, &ch, &offX, &offY); hr == 0 {
		full := bgraImage(pix, cw, ch)
		pr := cropRGBA(full, image.Rect(int(offX), int(offY), int(offX)+w.W, int(offY)+w.H))
		if img == nil || !blank(pr) {
			return fitRGBA(pr, w.W, w.H), nil
		}
	} else if img == nil {
		return nil, fmt.Errorf("%v; PrintWindow: HRESULT %#x", wgcErr, uint32(hr))
	}
	return fitRGBA(img, w.W, w.H), nil // black either way (exclusive fullscreen?)
}
