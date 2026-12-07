/* askpw の確認用 CLI（C 版）。プロンプトを printf したあと fflush せずに stdin から読む。
 * glibc は行バッファの stdin から読む前に stdout を flush するので、プロンプトは端末に出るはず。 */
#include <stdio.h>
#include <string.h>
#include <termios.h>
#include <unistd.h>

int main(void) {
    struct termios old, noecho;
    char buf[256];

    printf("Password: "); /* fflush しない */
    tcgetattr(STDIN_FILENO, &old);
    noecho = old;
    noecho.c_lflag &= ~ECHO;
    tcsetattr(STDIN_FILENO, TCSAFLUSH, &noecho);
    if (!fgets(buf, sizeof buf, stdin)) return 1;
    tcsetattr(STDIN_FILENO, TCSAFLUSH, &old);
    buf[strcspn(buf, "\r\n")] = '\0';
    int ok = strcmp(buf, "pw") == 0;
    printf("\nRESULT %s\n", ok ? "OK" : "NG");
    return ok ? 0 : 1;
}
