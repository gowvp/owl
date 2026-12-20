/* Only for old desktop updaters which execute MediaServer.exe -v.
 * Build without a C runtime: Windows' own APIs parse args and write stdout.
 */
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <shellapi.h>

void mainCRTStartup(void) {
    int argc = 0;
    LPWSTR *argv = CommandLineToArgvW(GetCommandLineW(), &argc);
    if (!argv || argc != 2 || argv[1][0] != L'-' ||
        argv[1][1] != L'v' || argv[1][2] != L'\0') {
        ExitProcess(2);
    }
    static const char msg[] = "Owl desktop updater compatibility probe (no media server)\r\n";
    DWORD written = 0;
    WriteFile(GetStdHandle(STD_OUTPUT_HANDLE), msg, sizeof(msg) - 1, &written, NULL);
    ExitProcess(0);
}
