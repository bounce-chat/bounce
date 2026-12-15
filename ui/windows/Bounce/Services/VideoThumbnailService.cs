using Microsoft.UI.Dispatching;
using Microsoft.UI.Xaml.Media.Imaging;
using System.Runtime.InteropServices.WindowsRuntime;
using Windows.Graphics.DirectX.Direct3D11;
using Windows.Graphics.Imaging;
using Windows.Media.Core;
using Windows.Media.Playback;

namespace Bounce.Services;

/// <summary>
/// Extracts video thumbnails asynchronously directly from BounceBlobStream
/// (zero plaintext temp files on disk) using MediaPlayer frame-server mode.
/// Falls back cleanly to a dark placeholder if a codec is unsupported.
/// </summary>
public sealed class VideoThumbnailService
{
    private readonly DispatcherQueue _dispatcher;
    private readonly Dictionary<string, (WriteableBitmap? Bitmap, int Width, int Height, bool Failed)> _cache = new(StringComparer.OrdinalIgnoreCase);
    private readonly HashSet<string> _inFlight = new(StringComparer.OrdinalIgnoreCase);
    private readonly SemaphoreSlim _sem = new(2, 2);

    public event Action<string>? ThumbnailReady;

    public VideoThumbnailService(DispatcherQueue dispatcher)
    {
        _dispatcher = dispatcher;
    }

    public bool TryGet(string fileId, out WriteableBitmap? bitmap, out int w, out int h)
    {
        if (_cache.TryGetValue(fileId, out var entry) && !entry.Failed && entry.Bitmap is not null)
        {
            bitmap = entry.Bitmap;
            w = entry.Width;
            h = entry.Height;
            return true;
        }
        bitmap = null;
        w = 0;
        h = 0;
        return false;
    }

    public void InvalidateFailed(string fileId)
    {
        if (_cache.TryGetValue(fileId, out var e) && e.Failed)
        {
            _cache.Remove(fileId);
        }
    }

    public void Request(string fileId, string fileName)
    {
        if (string.IsNullOrEmpty(fileId) || _cache.ContainsKey(fileId) || !_inFlight.Add(fileId)) return;
        _ = ExtractAsync(fileId, fileName);
    }

    private async Task ExtractAsync(string fileId, string fileName)
    {
        await _sem.WaitAsync();
        BounceBlobStream? stream = null;
        MediaPlayer? player = null;
        try
        {
            var (s, err) = BounceBlobStream.Open(fileId);
            if (s is null || !string.IsNullOrEmpty(err))
            {
                MarkFailed(fileId);
                return;
            }
            stream = s;
            player = new MediaPlayer
            {
                IsVideoFrameServerEnabled = true,
                IsMuted = true,
                AutoPlay = false,
            };

            var tcs = new TaskCompletionSource<(byte[] Bgra, int W, int H)?>(TaskCreationOptions.RunContinuationsAsynchronously);
            using var cts = new CancellationTokenSource(TimeSpan.FromSeconds(8));
            using var reg = cts.Token.Register(() => tcs.TrySetResult(null));

            player.MediaFailed += (_, _) => tcs.TrySetResult(null);
            player.VideoFrameAvailable += (mp, _) =>
            {
                if (tcs.Task.IsCompleted) return;
                try
                {
                    int vw = (int)mp.PlaybackSession.NaturalVideoWidth;
                    int vh = (int)mp.PlaybackSession.NaturalVideoHeight;
                    if (vw <= 0 || vh <= 0)
                    {
                        tcs.TrySetResult(null);
                        return;
                    }
                    int dw = vw, dh = vh;
                    const int maxDim = 480;
                    if (dw > maxDim || dh > maxDim)
                    {
                        if (dw >= dh)
                        {
                            dh = Math.Max(1, (int)Math.Round(vh * (double)maxDim / vw));
                            dw = maxDim;
                        }
                        else
                        {
                            dw = Math.Max(1, (int)Math.Round(vw * (double)maxDim / vh));
                            dh = maxDim;
                        }
                    }

                    using var sb = new SoftwareBitmap(BitmapPixelFormat.Bgra8, dw, dh, BitmapAlphaMode.Premultiplied);
                    using var surface = Direct3D11SurfaceHelper.CreateFromSoftwareBitmap(sb);
                    if (surface is null)
                    {
                        tcs.TrySetResult(null);
                        return;
                    }
                    mp.CopyFrameToVideoSurface(surface);
                    byte[] pixels = new byte[dw * dh * 4];
                    sb.CopyToBuffer(pixels.AsBuffer());
                    tcs.TrySetResult((pixels, dw, dh));
                }
                catch
                {
                    tcs.TrySetResult(null);
                }
            };

            player.Source = MediaSource.CreateFromStream(stream, BounceBlobStream.MimeTypeForFilename(fileName));
            player.Play();

            var result = await tcs.Task;
            if (result is null)
            {
                MarkFailed(fileId);
                return;
            }

            var (bgra, w, h) = result.Value;
            _dispatcher.TryEnqueue(() =>
            {
                _inFlight.Remove(fileId);
                var bmp = new WriteableBitmap(w, h);
                using Stream dst = bmp.PixelBuffer.AsStream();
                dst.Write(bgra, 0, bgra.Length);
                bmp.Invalidate();
                _cache[fileId] = (bmp, w, h, false);
                ThumbnailReady?.Invoke(fileId);
            });
        }
        catch
        {
            MarkFailed(fileId);
        }
        finally
        {
            try { player?.Dispose(); } catch { }
            try { stream?.Dispose(); } catch { }
            _sem.Release();
        }
    }

    private void MarkFailed(string fileId)
    {
        _dispatcher.TryEnqueue(() =>
        {
            _inFlight.Remove(fileId);
            _cache[fileId] = (null, 0, 0, true);
        });
    }

    private static class Direct3D11SurfaceHelper
    {
        public static IDirect3DSurface? CreateFromSoftwareBitmap(SoftwareBitmap sb)
        {
            try
            {
                // SoftwareBitmap does not directly implement IDirect3DSurface; use Canvas/VideoFrame fallback safely.
                using var vf = Windows.Media.VideoFrame.CreateWithSoftwareBitmap(sb);
                return vf.Direct3DSurface;
            }
            catch
            {
                return null;
            }
        }
    }
}
