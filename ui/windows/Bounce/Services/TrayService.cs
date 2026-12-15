using Bounce.I18n;
using System.Runtime.InteropServices;

namespace Bounce.Services;

/// <summary>
/// Zero-dependency Win32 Shell_NotifyIconW system tray icon supporting
/// left-click restore/foreground and right-click localized Show Bounce / Quit menu.
/// </summary>
public sealed unsafe partial class TrayService : IDisposable
{
    private const uint WM_APP = 0x8000;
    private const uint WM_TRAYICON = WM_APP + 42;
    private const uint WM_LBUTTONUP = 0x0202;
    private const uint WM_RBUTTONUP = 0x0205;
    private const uint WM_CONTEXTMENU = 0x007B;
    private const uint WM_COMMAND = 0x0111;

    private const uint NIM_ADD = 0x00000000;
    private const uint NIM_MODIFY = 0x00000001;
    private const uint NIM_DELETE = 0x00000002;
    private const uint NIF_MESSAGE = 0x00000001;
    private const uint NIF_ICON = 0x00000002;
    private const uint NIF_TIP = 0x00000004;

    private const uint MF_STRING = 0x00000000;
    private const uint TPM_RETURNCMD = 0x0100;
    private const uint TPM_RIGHTBUTTON = 0x0002;
    private const uint IDI_APPLICATION = 32512;
    private const uint IMAGE_ICON = 1;
    private const uint LR_LOADFROMFILE = 0x00000010;
    private const uint LR_DEFAULTSIZE = 0x00000040;

    private const int CMD_SHOW = 1001;
    private const int CMD_QUIT = 1002;

    private nint _msgHwnd;
    private nint _hIcon;
    private bool _ownsIcon;
    private bool _visible;
    private WndProcDelegate? _wndProc;

    public event Action? ShowRequested;
    public event Action? QuitRequested;

    public bool IsVisible => _visible;

    private delegate nint WndProcDelegate(nint hWnd, uint msg, nuint wParam, nint lParam);

    [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
    private struct WNDCLASSEXW
    {
        public uint cbSize;
        public uint style;
        public nint lpfnWndProc;
        public int cbClsExtra;
        public int cbWndExtra;
        public nint hInstance;
        public nint hIcon;
        public nint hCursor;
        public nint hbrBackground;
        public string? lpszMenuName;
        public string lpszClassName;
        public nint hIconSm;
    }

    [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
    private struct NOTIFYICONDATAW
    {
        public uint cbSize;
        public nint hWnd;
        public uint uID;
        public uint uFlags;
        public uint uCallbackMessage;
        public nint hIcon;
        public fixed char szTip[128];
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct POINT
    {
        public int X;
        public int Y;
    }

    [DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern ushort RegisterClassExW(ref WNDCLASSEXW lpWndClass);

    [DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern nint CreateWindowExW(
        uint dwExStyle, string lpClassName, string lpWindowName, uint dwStyle,
        int x, int y, int nWidth, int nHeight, nint hWndParent, nint hMenu, nint hInstance, nint lpParam);

    [DllImport("user32.dll")]
    private static extern bool DestroyWindow(nint hWnd);

    [DllImport("user32.dll")]
    private static extern nint DefWindowProcW(nint hWnd, uint msg, nuint wParam, nint lParam);

    [DllImport("user32.dll")]
    private static extern nint LoadIconW(nint hInstance, nint lpIconName);

    [DllImport("user32.dll", CharSet = CharSet.Unicode)]
    private static extern nint LoadImageW(nint hInst, string lpszName, uint uType, int cxDesired, int cyDesired, uint fuLoad);

    [DllImport("user32.dll")]
    private static extern bool DestroyIcon(nint hIcon);

    [DllImport("user32.dll")]
    private static extern nint CreatePopupMenu();

    [DllImport("user32.dll", CharSet = CharSet.Unicode)]
    private static extern bool AppendMenuW(nint hMenu, uint uFlags, nuint uIDNewItem, string lpNewItem);

    [DllImport("user32.dll")]
    private static extern bool DestroyMenu(nint hMenu);

    [DllImport("user32.dll")]
    private static extern uint TrackPopupMenuEx(nint hMenu, uint uFlags, int x, int y, nint hwnd, nint lptpm);

    [DllImport("user32.dll")]
    private static extern bool GetCursorPos(out POINT lpPoint);

    [DllImport("user32.dll")]
    private static extern bool SetForegroundWindow(nint hWnd);

    [DllImport("shell32.dll", CharSet = CharSet.Unicode)]
    private static extern bool Shell_NotifyIconW(uint dwMessage, ref NOTIFYICONDATAW lpData);

    [DllImport("kernel32.dll", CharSet = CharSet.Unicode)]
    private static extern nint GetModuleHandleW(string? lpModuleName);

    public void SetEnabled(bool enabled)
    {
        if (enabled == _visible) return;
        if (enabled) Show();
        else Hide();
    }

    private void Show()
    {
        EnsureMessageWindow();
        if (_msgHwnd == 0) return;

        var data = BuildIconData();
        if (Shell_NotifyIconW(NIM_ADD, ref data))
        {
            _visible = true;
        }
    }

    private void Hide()
    {
        if (!_visible || _msgHwnd == 0) return;
        var data = BuildIconData();
        Shell_NotifyIconW(NIM_DELETE, ref data);
        _visible = false;
    }

    public void RefreshTooltip()
    {
        if (!_visible || _msgHwnd == 0) return;
        var data = BuildIconData();
        Shell_NotifyIconW(NIM_MODIFY, ref data);
    }

    private NOTIFYICONDATAW BuildIconData()
    {
        var data = new NOTIFYICONDATAW
        {
            cbSize = (uint)sizeof(NOTIFYICONDATAW),
            hWnd = _msgHwnd,
            uID = 1,
            uFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP,
            uCallbackMessage = WM_TRAYICON,
            hIcon = _hIcon,
        };
        string tip = Strings.AppName();
        int len = Math.Min(tip.Length, 127);
        for (int i = 0; i < len; i++) data.szTip[i] = tip[i];
        data.szTip[len] = '\0';
        return data;
    }

    private void EnsureMessageWindow()
    {
        if (_msgHwnd != 0) return;
        nint hInst = GetModuleHandleW(null);
        _wndProc = WndProc;
        string className = $"BounceTrayWnd_{Environment.ProcessId}";
        var wc = new WNDCLASSEXW
        {
            cbSize = (uint)Marshal.SizeOf<WNDCLASSEXW>(),
            lpfnWndProc = Marshal.GetFunctionPointerForDelegate(_wndProc),
            hInstance = hInst,
            lpszClassName = className,
        };
        RegisterClassExW(ref wc);
        _msgHwnd = CreateWindowExW(0, className, "BounceTray", 0, 0, 0, 0, 0, 0, 0, hInst, 0);
        string icoPath = Path.Combine(AppContext.BaseDirectory, "Assets", "bounce.ico");
        if (File.Exists(icoPath))
        {
            _hIcon = LoadImageW(0, icoPath, IMAGE_ICON, 0, 0, LR_LOADFROMFILE | LR_DEFAULTSIZE);
            _ownsIcon = _hIcon != 0;
        }
        if (_hIcon == 0) _hIcon = LoadIconW(hInst, (nint)32512);
        if (_hIcon == 0) _hIcon = LoadIconW(0, (nint)IDI_APPLICATION);
    }

    private nint WndProc(nint hWnd, uint msg, nuint wParam, nint lParam)
    {
        if (msg == WM_TRAYICON)
        {
            uint ev = (uint)(lParam.ToInt64() & 0xFFFF);
            if (ev == WM_LBUTTONUP)
            {
                ShowRequested?.Invoke();
                return 0;
            }
            if (ev is WM_RBUTTONUP or WM_CONTEXTMENU)
            {
                ShowContextMenu();
                return 0;
            }
        }
        return DefWindowProcW(hWnd, msg, wParam, lParam);
    }

    private void ShowContextMenu()
    {
        nint menu = CreatePopupMenu();
        if (menu == 0) return;
        try
        {
            AppendMenuW(menu, MF_STRING, CMD_SHOW, Strings.TrayShow());
            AppendMenuW(menu, MF_STRING, CMD_QUIT, Strings.ActionQuit());
            GetCursorPos(out POINT pt);
            SetForegroundWindow(_msgHwnd);
            uint cmd = TrackPopupMenuEx(menu, TPM_RETURNCMD | TPM_RIGHTBUTTON, pt.X, pt.Y, _msgHwnd, 0);
            if (cmd == CMD_SHOW) ShowRequested?.Invoke();
            else if (cmd == CMD_QUIT) QuitRequested?.Invoke();
        }
        finally
        {
            DestroyMenu(menu);
        }
    }

    public void Dispose()
    {
        Hide();
        if (_ownsIcon && _hIcon != 0)
        {
            DestroyIcon(_hIcon);
            _hIcon = 0;
            _ownsIcon = false;
        }
        if (_msgHwnd != 0)
        {
            DestroyWindow(_msgHwnd);
            _msgHwnd = 0;
        }
    }
}
