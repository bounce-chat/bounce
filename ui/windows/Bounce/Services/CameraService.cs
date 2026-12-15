using Bounce.Interop;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Xaml.Media.Imaging;
using System.Runtime.InteropServices.WindowsRuntime;
using Windows.Graphics.Imaging;
using Windows.Media.Capture;
using Windows.Media.Capture.Frames;
using Windows.Media.MediaProperties;

namespace Bounce.Services;

/// <summary>
/// Live webcam QR scanner using Windows.Media.Capture.MediaCapture + MediaFrameReader.
/// Preserves 1:1 square pixels (up to 1280x720) and gracefully reports unavailability
/// when no camera exists or permission is denied so paste-a-code stays first-class.
/// </summary>
public sealed class CameraService : IDisposable
{
    private readonly DispatcherQueue _dispatcher;
    private MediaCapture? _capture;
    private MediaFrameReader? _reader;
    private int _processingFrame;
    private long _lastDecodeMs;
    private bool _stopped;

    public event Action<WriteableBitmap>? FrameReady;
    public event Action<string>? QrCodeDetected;

    public CameraService(DispatcherQueue dispatcher)
    {
        _dispatcher = dispatcher;
    }

    public async Task<string?> StartAsync()
    {
        Stop();
        _stopped = false;
        try
        {
            var groups = await MediaFrameSourceGroup.FindAllAsync();
            MediaFrameSourceGroup? selectedGroup = null;
            MediaFrameSourceInfo? selectedInfo = null;
            foreach (var g in groups)
            {
                foreach (var info in g.SourceInfos)
                {
                    if (info.SourceKind == MediaFrameSourceKind.Color && info.MediaStreamType == MediaStreamType.VideoPreview)
                    {
                        selectedGroup = g;
                        selectedInfo = info;
                        break;
                    }
                }
                if (selectedGroup is not null) break;
            }
            if (selectedGroup is null || selectedInfo is null)
            {
                return "no_camera";
            }

            _capture = new MediaCapture();
            await _capture.InitializeAsync(new MediaCaptureInitializationSettings
            {
                SourceGroup = selectedGroup,
                SharingMode = MediaCaptureSharingMode.SharedReadOnly,
                StreamingCaptureMode = StreamingCaptureMode.Video,
                MemoryPreference = MediaCaptureMemoryPreference.Cpu,
            });

            var frameSource = _capture.FrameSources[selectedInfo.Id];
            // Pick a 1:1 pixel aspect ratio format up to 1280x720 for clean QR detection.
            var preferred = frameSource.SupportedFormats
                .Where(f => f.VideoFormat.Width <= 1280 && f.VideoFormat.Height <= 720)
                .OrderByDescending(f => f.VideoFormat.Width * f.VideoFormat.Height)
                .FirstOrDefault();
            if (preferred is not null)
            {
                await frameSource.SetFormatAsync(preferred);
            }

            _reader = await _capture.CreateFrameReaderAsync(frameSource, MediaEncodingSubtypes.Bgra8);
            _reader.FrameArrived += OnFrameArrived;
            var status = await _reader.StartAsync();
            if (status != MediaFrameReaderStartStatus.Success)
            {
                Stop();
                return status.ToString();
            }
            return null;
        }
        catch (UnauthorizedAccessException)
        {
            Stop();
            return "permission_denied";
        }
        catch (Exception ex)
        {
            Stop();
            return ex.Message;
        }
    }

    private void OnFrameArrived(MediaFrameReader sender, MediaFrameArrivedEventArgs args)
    {
        if (_stopped || Interlocked.Exchange(ref _processingFrame, 1) != 0) return;
        try
        {
            using var frame = sender.TryAcquireLatestFrame();
            var sb = frame?.VideoMediaFrame?.SoftwareBitmap;
            if (sb is null) return;

            using var bgra = SoftwareBitmap.Convert(sb, BitmapPixelFormat.Bgra8, BitmapAlphaMode.Premultiplied);
            int w = bgra.PixelWidth;
            int h = bgra.PixelHeight;
            byte[] pixels = new byte[w * h * 4];
            bgra.CopyToBuffer(pixels.AsBuffer());

            long nowMs = Environment.TickCount64;
            string? decoded = null;
            if (nowMs - _lastDecodeMs >= 250)
            {
                _lastDecodeMs = nowMs;
                decoded = NativeEngine.DecodeQrBgra(pixels, w, h);
            }

            _dispatcher.TryEnqueue(() =>
            {
                if (_stopped) return;
                var bmp = new WriteableBitmap(w, h);
                using Stream s = bmp.PixelBuffer.AsStream();
                s.Write(pixels, 0, pixels.Length);
                bmp.Invalidate();
                FrameReady?.Invoke(bmp);
                if (!string.IsNullOrEmpty(decoded))
                {
                    QrCodeDetected?.Invoke(decoded);
                }
            });
        }
        catch
        {
        }
        finally
        {
            Interlocked.Exchange(ref _processingFrame, 0);
        }
    }

    public void Stop()
    {
        _stopped = true;
        if (_reader is not null)
        {
            _reader.FrameArrived -= OnFrameArrived;
            try { _reader.Dispose(); } catch { }
            _reader = null;
        }
        if (_capture is not null)
        {
            try { _capture.Dispose(); } catch { }
            _capture = null;
        }
    }

    public void Dispose() => Stop();
}
