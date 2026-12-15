using Bounce.Interop;
using Microsoft.UI.Xaml;

namespace Bounce;

public partial class App : Application
{
    private Window? _window;

    public App()
    {
        InitializeComponent();
        UnhandledException += (_, e) => LogCrash("WinUI.UnhandledException", e.Exception);
        AppDomain.CurrentDomain.UnhandledException += (_, e) => LogCrash("AppDomain.UnhandledException", e.ExceptionObject as Exception);
        TaskScheduler.UnobservedTaskException += (_, e) => LogCrash("TaskScheduler.UnobservedTaskException", e.Exception);
    }

    private static void LogCrash(string source, Exception? ex)
    {
        try
        {
            string dir = NativeEngine.GetConfigDirectory();
            string logPath = Path.Combine(dir, "ui-crash.log");
            File.AppendAllText(logPath, $"[{DateTimeOffset.Now:O}] {source}: {ex}\n\n");
        }
        catch
        {
        }
    }

    protected override void OnLaunched(LaunchActivatedEventArgs args)
    {
        NativeEngine.VerifyBindingVersion();
        _window = new MainWindow();
        _window.Activate();
    }
}
