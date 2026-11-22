// Screen-sharing capture on Windows. Windows 8+: DXGI Desktop Duplication of
// the primary output, which blocks until the screen changes and reports dirty
// and move rectangles. Windows 7, or when duplication is unavailable (remote
// sessions, some drivers): a GDI BitBlt each frame, diffed tile by tile.
package main

/*
#cgo LDFLAGS: -ld3d11 -ldxgi -ldxguid -lgdi32 -luser32
#define COBJMACROS
#include <windows.h>
#include <d3d11.h>
#include <dxgi1_6.h>
#include <stdlib.h>
#include <string.h>

enum { LD_NONE = 0, LD_FRAME = 1, LD_LOST = -1, LD_ERR = -2 };
#define LD_MAX_RECTS 256

typedef struct {
	ID3D11Device *dev;
	ID3D11DeviceContext *ctx;
	IDXGIOutputDuplication *dup;
	ID3D11Texture2D *staging;
	int w, h;
	RECT rects[LD_MAX_RECTS];
	int n, full;
	HRESULT hr;
	int hdr;        // frames are R16G16B16A16_FLOAT scRGB (an HDR display)
	float white;    // scRGB value of SDR white, from the "SDR content brightness" setting
	HRESULT hdrHr;  // why HDR duplication failed on an HDR display, else 0
} ldDup;

#define LD_RELEASE(x) do { if (x) { IUnknown_Release((IUnknown *)(x)); (x) = NULL; } } while (0)

static void ldDupClose(ldDup *d) {
	LD_RELEASE(d->staging);
	LD_RELEASE(d->dup);
	LD_RELEASE(d->ctx);
	LD_RELEASE(d->dev);
}

// ldSDRWhite returns the scRGB value Windows shows SDR white at on the display
// with GDI name gdi (1.0 = 80 nits). 1.0 if unknown.
static float ldSDRWhite(const WCHAR *gdi) {
	UINT32 np = 0, nm = 0;
	float w = 1.0f;
	if (GetDisplayConfigBufferSizes(QDC_ONLY_ACTIVE_PATHS, &np, &nm) != ERROR_SUCCESS) return w;
	DISPLAYCONFIG_PATH_INFO *p = calloc(np, sizeof *p);
	DISPLAYCONFIG_MODE_INFO *m = calloc(nm, sizeof *m);
	if (p && m && QueryDisplayConfig(QDC_ONLY_ACTIVE_PATHS, &np, p, &nm, m, NULL) == ERROR_SUCCESS) {
		for (UINT32 i = 0; i < np; i++) {
			DISPLAYCONFIG_SOURCE_DEVICE_NAME src = {0};
			src.header.type = DISPLAYCONFIG_DEVICE_INFO_GET_SOURCE_NAME;
			src.header.size = sizeof src;
			src.header.adapterId = p[i].sourceInfo.adapterId;
			src.header.id = p[i].sourceInfo.id;
			if (DisplayConfigGetDeviceInfo(&src.header) != ERROR_SUCCESS || wcscmp(src.viewGdiDeviceName, gdi) != 0) continue;
			DISPLAYCONFIG_SDR_WHITE_LEVEL wl = {0};
			wl.header.type = DISPLAYCONFIG_DEVICE_INFO_GET_SDR_WHITE_LEVEL;
			wl.header.size = sizeof wl;
			wl.header.adapterId = p[i].targetInfo.adapterId;
			wl.header.id = p[i].targetInfo.id;
			if (DisplayConfigGetDeviceInfo(&wl.header) == ERROR_SUCCESS && wl.SDRWhiteLevel > 0) w = wl.SDRWhiteLevel / 1000.0f;
			break;
		}
	}
	free(p);
	free(m);
	return w;
}

// ldDupHDR duplicates out as float scRGB if it shows HDR (Windows 10 1803+).
// The 8-bit duplication of an HDR desktop is washed out and overexposed.
static void ldDupHDR(ldDup *d, IDXGIOutput *out, const WCHAR *gdi) {
	IDXGIOutput6 *o6 = NULL;
	if (FAILED(IDXGIOutput_QueryInterface(out, &IID_IDXGIOutput6, (void **)&o6))) return;
	DXGI_OUTPUT_DESC1 d1;
	if (SUCCEEDED(IDXGIOutput6_GetDesc1(o6, &d1)) && d1.ColorSpace == DXGI_COLOR_SPACE_RGB_FULL_G2084_NONE_P2020) {
		DXGI_FORMAT fmt = DXGI_FORMAT_R16G16B16A16_FLOAT;
		d->hdrHr = IDXGIOutput5_DuplicateOutput1((IDXGIOutput5 *)o6, (IUnknown *)d->dev, 0, 1, &fmt, &d->dup);
		if (SUCCEEDED(d->hdrHr)) {
			d->hdr = 1;
			d->white = ldSDRWhite(gdi);
			d->hdrHr = 0;
		}
	}
	LD_RELEASE(o6);
}

// ldDupOpen duplicates the output at desktop origin (0,0), the primary display.
static HRESULT ldDupOpen(ldDup *d) {
	IDXGIFactory1 *f = NULL;
	HRESULT hr = CreateDXGIFactory1(&IID_IDXGIFactory1, (void **)&f);
	if (FAILED(hr)) return hr;
	hr = DXGI_ERROR_NOT_FOUND;
	IDXGIAdapter1 *ad = NULL;
	for (UINT ai = 0; d->dup == NULL && IDXGIFactory1_EnumAdapters1(f, ai, &ad) == S_OK; ai++) {
		IDXGIOutput *out = NULL;
		for (UINT oi = 0; d->dup == NULL && IDXGIAdapter1_EnumOutputs(ad, oi, &out) == S_OK; oi++) {
			DXGI_OUTPUT_DESC od;
			IDXGIOutput_GetDesc(out, &od);
			if (od.AttachedToDesktop && od.DesktopCoordinates.left == 0 && od.DesktopCoordinates.top == 0) {
				hr = D3D11CreateDevice((IDXGIAdapter *)ad, D3D_DRIVER_TYPE_UNKNOWN, NULL, 0, NULL, 0,
					D3D11_SDK_VERSION, &d->dev, NULL, &d->ctx);
				d->hdr = 0;
				d->hdrHr = 0;
				if (SUCCEEDED(hr)) ldDupHDR(d, out, od.DeviceName);
				if (SUCCEEDED(hr) && d->dup == NULL) {
					IDXGIOutput1 *o1 = NULL;
					hr = IDXGIOutput_QueryInterface(out, &IID_IDXGIOutput1, (void **)&o1); // fails on Windows 7
					if (SUCCEEDED(hr)) hr = IDXGIOutput1_DuplicateOutput(o1, (IUnknown *)d->dev, &d->dup);
					LD_RELEASE(o1);
				}
				if (SUCCEEDED(hr)) {
					DXGI_OUTDUPL_DESC dd;
					IDXGIOutputDuplication_GetDesc(d->dup, &dd);
					d->w = dd.ModeDesc.Width;
					d->h = dd.ModeDesc.Height;
				}
			}
			LD_RELEASE(out);
		}
		LD_RELEASE(ad);
	}
	LD_RELEASE(f);
	if (FAILED(hr)) ldDupClose(d);
	return hr;
}

// ldDupNext waits up to ms for a change. On LD_FRAME the frame is mapped at
// *pix and stays so until ldDupDone; d->rects holds the damage.
static int ldDupNext(ldDup *d, UINT ms, void **pix, UINT *pitch) {
	DXGI_OUTDUPL_FRAME_INFO fi;
	IDXGIResource *res = NULL;
	HRESULT hr = IDXGIOutputDuplication_AcquireNextFrame(d->dup, ms, &fi, &res);
	if (hr == DXGI_ERROR_WAIT_TIMEOUT) return LD_NONE;
	d->hr = hr;
	if (hr == DXGI_ERROR_ACCESS_LOST) return LD_LOST; // desktop switch, mode change, UAC prompt
	if (FAILED(hr)) return LD_ERR;
	if (fi.LastPresentTime.QuadPart == 0) { // pointer moved, image unchanged
		LD_RELEASE(res);
		IDXGIOutputDuplication_ReleaseFrame(d->dup);
		return LD_NONE;
	}
	UINT need = 0;
	d->n = 0;
	d->full = 0;
	DXGI_OUTDUPL_MOVE_RECT mv[LD_MAX_RECTS];
	hr = IDXGIOutputDuplication_GetFrameMoveRects(d->dup, sizeof mv, mv, &need);
	if (FAILED(hr)) d->full = 1;
	else for (UINT i = 0; i < need / sizeof mv[0]; i++) d->rects[d->n++] = mv[i].DestinationRect;
	hr = IDXGIOutputDuplication_GetFrameDirtyRects(d->dup, (UINT)(sizeof(RECT) * (LD_MAX_RECTS - d->n)), d->rects + d->n, &need);
	if (FAILED(hr)) d->full = 1;
	else d->n += need / sizeof(RECT);

	ID3D11Texture2D *tex = NULL;
	hr = IDXGIResource_QueryInterface(res, &IID_ID3D11Texture2D, (void **)&tex);
	LD_RELEASE(res);
	if (SUCCEEDED(hr) && d->staging == NULL) {
		D3D11_TEXTURE2D_DESC td;
		ID3D11Texture2D_GetDesc(tex, &td);
		td.Usage = D3D11_USAGE_STAGING;
		td.BindFlags = 0;
		td.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
		td.MiscFlags = 0;
		td.MipLevels = 1;
		td.ArraySize = 1;
		hr = ID3D11Device_CreateTexture2D(d->dev, &td, NULL, &d->staging);
	}
	D3D11_MAPPED_SUBRESOURCE m;
	if (SUCCEEDED(hr)) {
		ID3D11DeviceContext_CopyResource(d->ctx, (ID3D11Resource *)d->staging, (ID3D11Resource *)tex);
		hr = ID3D11DeviceContext_Map(d->ctx, (ID3D11Resource *)d->staging, 0, D3D11_MAP_READ, 0, &m);
	}
	LD_RELEASE(tex);
	if (FAILED(hr)) {
		d->hr = hr;
		IDXGIOutputDuplication_ReleaseFrame(d->dup);
		return LD_ERR;
	}
	*pix = m.pData;
	*pitch = m.RowPitch;
	return LD_FRAME;
}

static void ldDupDone(ldDup *d) {
	ID3D11DeviceContext_Unmap(d->ctx, (ID3D11Resource *)d->staging, 0);
	IDXGIOutputDuplication_ReleaseFrame(d->dup);
}

static void ldScreenSize(int *w, int *h) {
	*w = GetSystemMetrics(SM_CXSCREEN);
	*h = GetSystemMetrics(SM_CYSCREEN);
}

#define LD_CURSOR_MAX 128

// ldCursor draws the current cursor on black and on white and derives
// premultiplied RGBA from the pair, which covers colour, alpha and monochrome
// cursors alike. out holds LD_CURSOR_MAX^2 pixels. Returns 0 if hidden.
static int ldCursor(unsigned char *out, int *w, int *h, int *hx, int *hy) {
	CURSORINFO ci = {sizeof ci};
	if (!GetCursorInfo(&ci) || !(ci.flags & CURSOR_SHOWING) || !ci.hCursor) return 0;
	ICONINFO ii;
	if (!GetIconInfo(ci.hCursor, &ii)) return 0;
	BITMAP bm;
	GetObject(ii.hbmColor ? ii.hbmColor : ii.hbmMask, sizeof bm, &bm);
	int cw = bm.bmWidth, ch = ii.hbmColor ? bm.bmHeight : bm.bmHeight / 2; // mono masks stack AND over XOR
	*hx = ii.xHotspot;
	*hy = ii.yHotspot;
	if (ii.hbmColor) DeleteObject(ii.hbmColor);
	if (ii.hbmMask) DeleteObject(ii.hbmMask);
	if (cw <= 0 || ch <= 0) return 0;
	if (cw > LD_CURSOR_MAX) cw = LD_CURSOR_MAX;
	if (ch > LD_CURSOR_MAX) ch = LD_CURSOR_MAX;

	BITMAPINFO bi = {0};
	bi.bmiHeader.biSize = sizeof bi.bmiHeader;
	bi.bmiHeader.biWidth = cw;
	bi.bmiHeader.biHeight = -ch; // top-down
	bi.bmiHeader.biPlanes = 1;
	bi.bmiHeader.biBitCount = 32;
	HDC sdc = GetDC(NULL);
	HDC mdc = CreateCompatibleDC(sdc);
	unsigned char *bits = NULL;
	HBITMAP bmp = CreateDIBSection(mdc, &bi, DIB_RGB_COLORS, (void **)&bits, NULL, 0);
	int ok = bmp != NULL;
	if (ok) {
		HGDIOBJ old = SelectObject(mdc, bmp);
		size_t n = (size_t)cw * ch * 4;
		static unsigned char black[LD_CURSOR_MAX * LD_CURSOR_MAX * 4];
		memset(bits, 0, n);
		DrawIconEx(mdc, 0, 0, ci.hCursor, cw, ch, 0, NULL, DI_NORMAL);
		GdiFlush();
		memcpy(black, bits, n);
		memset(bits, 0xFF, n);
		DrawIconEx(mdc, 0, 0, ci.hCursor, cw, ch, 0, NULL, DI_NORMAL);
		GdiFlush();
		for (size_t i = 0; i < n; i += 4) { // BGRA -> premultiplied RGBA
			int a = 255 - ((int)bits[i + 1] - (int)black[i + 1]);
			if (a < 0) a = 0;
			if (a > 255) a = 255;
			out[i] = black[i + 2];
			out[i + 1] = black[i + 1];
			out[i + 2] = black[i];
			out[i + 3] = (unsigned char)a;
		}
		SelectObject(mdc, old);
		DeleteObject(bmp);
	}
	DeleteDC(mdc);
	ReleaseDC(NULL, sdc);
	*w = cw;
	*h = ch;
	return ok;
}
*/
import "C"

import (
	"fmt"
	"image"
	"time"
	"unsafe"

	"github.com/kbinani/screenshot"
)

type capturer struct {
	d        *C.ldDup // nil: GDI fallback
	frame    *image.RGBA
	lastGrab time.Time // GDI pacing
	hdr      *hdrToSDR // for an HDR display's float frames
	// blocked: Desktop Duplication is closed because the secure desktop (UAC
	// or Windows Security prompt, lock screen, Ctrl+Alt+Del) has the input.
	// No user process can capture it, GDI included, so the session waits it
	// out, retrying at retryAt, instead of ending.
	blocked bool
	retryAt time.Time
}

// eAccessDenied is what DuplicateOutput returns while the secure desktop is up.
const eAccessDenied = C.HRESULT(-0x7FF8FFFB) // 0x80070005
const secureRetry = time.Second

func newCapturer() (*capturer, error) {
	cp := &capturer{d: (*C.ldDup)(C.calloc(1, C.sizeof_ldDup))}
	if hr := C.ldDupOpen(cp.d); hr == eAccessDenied {
		cp.block(hr)
		return cp, nil
	} else if hr < 0 {
		appendLog(fmt.Sprintf("screen sharing: Desktop Duplication unavailable (HRESULT 0x%08X), using GDI capture", uint32(hr)))
		cp.dropDup()
		return cp, nil
	}
	appendLog(fmt.Sprintf("screen sharing: Desktop Duplication %dx%d%s", cp.d.w, cp.d.h, cp.hdrInfo()))
	return cp, nil
}

func (cp *capturer) dropDup() {
	if cp.d != nil {
		C.ldDupClose(cp.d)
		C.free(unsafe.Pointer(cp.d))
		cp.d = nil
	}
}

func (cp *capturer) close() { cp.dropDup() }

func (cp *capturer) block(hr C.HRESULT) {
	appendLog(fmt.Sprintf("screen sharing: secure desktop has the input (HRESULT 0x%08X), waiting for it to close", uint32(hr)))
	cp.blocked = true
	cp.retryAt = time.Now().Add(secureRetry)
}

// unblock retries Desktop Duplication; the viewer keeps its last frame meanwhile.
func (cp *capturer) unblock(wait time.Duration) bool {
	if d := time.Until(cp.retryAt); d > 0 {
		time.Sleep(min(d, wait))
		return false
	}
	cp.retryAt = time.Now().Add(secureRetry)
	if C.ldDupOpen(cp.d) < 0 {
		C.ldDupClose(cp.d)
		return false
	}
	appendLog("screen sharing: secure desktop closed, capturing again")
	cp.blocked = false
	cp.frame = nil // the viewer gets a full frame
	return true
}

// next waits up to wait for a screen change. The returned frame stays valid
// until the next call; dirty == nil means the whole frame changed.
func (cp *capturer) next(wait time.Duration) (*image.RGBA, []image.Rectangle, bool, error) {
	if cp.d == nil {
		return cp.nextGDI()
	}
	if cp.blocked && !cp.unblock(wait) {
		return nil, nil, false, nil
	}
	var pix unsafe.Pointer
	var pitch C.UINT
	switch C.ldDupNext(cp.d, C.UINT(wait/time.Millisecond), &pix, &pitch) {
	case C.LD_NONE:
		if cp.frame == nil {
			return cp.seed() // a static screen delivers no first frame
		}
		return nil, nil, false, nil
	case C.LD_LOST:
		appendLog(fmt.Sprintf("screen sharing: Desktop Duplication access lost (HRESULT 0x%08X), reopening", uint32(cp.d.hr)))
		C.ldDupClose(cp.d)
		if hr := C.ldDupOpen(cp.d); hr < 0 {
			C.ldDupClose(cp.d)
			cp.block(hr) // GDI can't see the secure desktop either: wait, don't fall back
		}
		cp.frame = nil // the viewer gets a full frame after the switch
		return nil, nil, false, nil
	case C.LD_ERR:
		return nil, nil, false, fmt.Errorf("Desktop Duplication: HRESULT 0x%08X", uint32(cp.d.hr))
	}
	defer C.ldDupDone(cp.d)
	w, h, p := int(cp.d.w), int(cp.d.h), int(pitch)
	src := unsafe.Slice((*byte)(pix), p*h)
	full := cp.d.full != 0
	if cp.frame == nil || cp.frame.Rect.Dx() != w || cp.frame.Rect.Dy() != h {
		cp.frame = image.NewRGBA(image.Rect(0, 0, w, h))
		full = true
	}
	if full {
		cp.convert(src, p, cp.frame.Rect)
		return cp.frame, nil, true, nil
	}
	dirty := make([]image.Rectangle, 0, cp.d.n)
	for _, r := range cp.d.rects[:cp.d.n] {
		d := image.Rect(int(r.left), int(r.top), int(r.right), int(r.bottom))
		dirty = append(dirty, d)
		cp.convert(src, p, d)
	}
	return cp.frame, dirty, true, nil
}

// seed grabs the whole primary display once with GDI. Desktop Duplication
// reports changes only, so without this a screen that stays still would never
// reach the viewer.
func (cp *capturer) seed() (*image.RGBA, []image.Rectangle, bool, error) {
	img, err := screenshot.CaptureRect(image.Rect(0, 0, int(cp.d.w), int(cp.d.h)))
	if err != nil {
		return nil, nil, false, err
	}
	cp.frame = img
	return img, nil, true, nil
}

func (cp *capturer) nextGDI() (*image.RGBA, []image.Rectangle, bool, error) {
	time.Sleep(frameInterval - time.Since(cp.lastGrab))
	cp.lastGrab = time.Now()
	var w, h C.int
	C.ldScreenSize(&w, &h)
	img, err := screenshot.CaptureRect(image.Rect(0, 0, int(w), int(h)))
	if err != nil {
		return nil, nil, false, err
	}
	return img, nil, true, nil
}

func (cp *capturer) cursor() (cursorShape, bool) {
	var buf [C.LD_CURSOR_MAX * C.LD_CURSOR_MAX * 4]byte
	var w, h, hx, hy C.int
	if C.ldCursor((*C.uchar)(unsafe.Pointer(&buf[0])), &w, &h, &hx, &hy) == 0 {
		return cursorShape{}, false
	}
	img := image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
	copy(img.Pix, buf[:len(img.Pix)])
	return cursorShape{img, image.Pt(int(hx), int(hy))}, true
}

// hdrInfo describes the HDR handling of the open duplication, for the log.
func (cp *capturer) hdrInfo() string {
	switch {
	case cp.d.hdr != 0:
		return fmt.Sprintf(", HDR tone-mapped to SDR (SDR white %.0f nits)", float32(cp.d.white)*scRGBNits)
	case cp.d.hdrHr != 0:
		return fmt.Sprintf(", HDR display but float capture failed (HRESULT 0x%08X): colours will look washed out", uint32(cp.d.hdrHr))
	}
	return ""
}

// convert copies rectangle r of the mapped duplication frame into cp.frame.
func (cp *capturer) convert(src []byte, pitch int, r image.Rectangle) {
	if cp.d.hdr == 0 {
		copyBGRA(cp.frame, src, pitch, r)
		return
	}
	if cp.hdr == nil || cp.hdr.white != float32(cp.d.white) {
		cp.hdr = newHDRToSDR(float32(cp.d.white))
	}
	cp.hdr.copy(cp.frame, src, pitch, r)
}
