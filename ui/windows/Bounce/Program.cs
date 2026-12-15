using Bounce.Interop;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Xaml;
using System.Runtime.InteropServices;

namespace Bounce;

public static partial class Program
{
    [LibraryImport("kernel32.dll")]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool AttachConsole(int dwProcessId);

    [STAThread]
    public static int Main(string[] args)
    {
        foreach (string arg in args)
        {
            if (arg is "-encrypted" or "--encrypted")
            {
                AttachConsole(-1);
                NativeEngine.VerifyBindingVersion();
                NativeEngine.bounce_start_encrypted();
                return 0;
            }
            if (arg == "--check-dll")
            {
                AttachConsole(-1);
                NativeEngine.VerifyBindingVersion();
                Console.WriteLine($"OK binding_version={NativeEngine.ExpectedBindingVersion} config_dir={NativeEngine.GetConfigDirectory()}");
                return 0;
            }
        }

        WinRT.ComWrappersSupport.InitializeComWrappers();
        Application.Start(p =>
        {
            var context = new DispatcherQueueSynchronizationContext(DispatcherQueue.GetForCurrentThread());
            SynchronizationContext.SetSynchronizationContext(context);
            new App();
        });
        return 0;
    }
}
