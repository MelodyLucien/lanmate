// LanMate 的 pty 支持：用 forkpty 启动带真实终端的子进程（Android 上即 /system/bin/sh）。
//
// Android 的公开 API 没有 openpty/forkpty，纯 Java 只能拿到管道，那样 shell 不是交互式的
// （没有行编辑、没有任务控制、isatty() 为假）。所以用一小段 JNI 调 bionic 自带的 forkpty。
//
// 本文件同时用于 Android（NDK）和桌面 JVM 单测（g++ + JDK 头文件）。按 C++ 编译，
// JNIEnv 一律走成员函数调用（env->Xxx(...)），不用 C 的 (*env)->Xxx(env, ...)。

#include <jni.h>

#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <fcntl.h>
#include <pty.h>
#include <signal.h>
#include <sys/ioctl.h>
#include <sys/wait.h>
#include <termios.h>
#include <unistd.h>

namespace {

void throw_errno(JNIEnv *env, const char *what, int err) {
    if (env->ExceptionCheck()) {
        return;
    }
    jclass cls = env->FindClass("java/io/IOException");
    if (cls != nullptr) {
        char msg[256];
        snprintf(msg, sizeof(msg), "%s: %s", what, strerror(err));
        env->ThrowNew(cls, msg);
    }
}

// 把 Java 的 byte[][] 转成以 NULL 结尾的 C 字符串数组。必须在 fork 之前调用。
// 返回的数组本身以及每个元素都需要 free。
bool bytes_to_cstrings(JNIEnv *env, jobjectArray array, char ***out, jsize *out_len) {
    jsize n = (array == nullptr) ? 0 : env->GetArrayLength(array);
    char **result = static_cast<char **>(calloc(static_cast<size_t>(n) + 1, sizeof(char *)));
    if (result == nullptr) {
        return false;
    }
    for (jsize i = 0; i < n; i++) {
        jbyteArray item = static_cast<jbyteArray>(env->GetObjectArrayElement(array, i));
        if (item == nullptr) {
            result[i] = strdup("");
            continue;
        }
        jsize len = env->GetArrayLength(item);
        char *s = static_cast<char *>(malloc(static_cast<size_t>(len) + 1));
        if (s == nullptr) {
            for (jsize j = 0; j < i; j++) free(result[j]);
            free(result);
            env->DeleteLocalRef(item);
            return false;
        }
        env->GetByteArrayRegion(item, 0, len, reinterpret_cast<jbyte *>(s));
        s[len] = '\0';
        result[i] = s;
        env->DeleteLocalRef(item);
    }
    result[n] = nullptr;
    *out = result;
    *out_len = n;
    return true;
}

// jbyteArray → 以 NULL 结尾的 C 字符串；入参为 NULL 时返回 NULL。必须在 fork 之前调用。
char *bytes_to_cstring(JNIEnv *env, jbyteArray jstr) {
    if (jstr == nullptr) {
        return nullptr;
    }
    jsize len = env->GetArrayLength(jstr);
    char *s = static_cast<char *>(malloc(static_cast<size_t>(len) + 1));
    if (s == nullptr) {
        return nullptr;
    }
    env->GetByteArrayRegion(jstr, 0, len, reinterpret_cast<jbyte *>(s));
    s[len] = '\0';
    return s;
}

void free_cstrings(char **strings, jsize len) {
    if (strings == nullptr) {
        return;
    }
    for (jsize i = 0; i < len; i++) free(strings[i]);
    free(strings);
}

constexpr int kMaxFdToClose = 1024;

}  // namespace

// JNI 方法名与 Kotlin 侧 dev.lanmate.app.core.JniPty 对应。

// int[2] spawn(byte[] cmd, byte[][] args, byte[][] env, int cols, int rows, byte[] cwd)
// 返回 {masterFd, pid}；exec 失败时抛 IOException。cwd 可为 NULL，表示沿用当前目录。
extern "C" JNIEXPORT jintArray JNICALL
Java_dev_lanmate_app_core_JniPty_spawn(JNIEnv *env, jobject, jbyteArray jcmd, jobjectArray jargs,
                                       jobjectArray jenv, jint cols, jint rows, jbyteArray jcwd) {
    jsize cmd_len = env->GetArrayLength(jcmd);
    char *cmd = static_cast<char *>(malloc(static_cast<size_t>(cmd_len) + 1));
    if (cmd == nullptr) {
        throw_errno(env, "malloc", ENOMEM);
        return nullptr;
    }
    env->GetByteArrayRegion(jcmd, 0, cmd_len, reinterpret_cast<jbyte *>(cmd));
    cmd[cmd_len] = '\0';

    char **argv = nullptr;
    char **envp = nullptr;
    char *cwd = bytes_to_cstring(env, jcwd);
    jsize argc = 0;
    jsize envc = 0;
    if (cwd == nullptr && jcwd != nullptr) {
        free(cmd);
        throw_errno(env, "malloc", ENOMEM);
        return nullptr;
    }
    if (!bytes_to_cstrings(env, jargs, &argv, &argc) || !bytes_to_cstrings(env, jenv, &envp, &envc)) {
        free(cmd);
        free(cwd);
        free_cstrings(argv, argc);
        throw_errno(env, "malloc", ENOMEM);
        return nullptr;
    }
    // argv[0] 缺省为命令本身
    if (argc == 0) {
        free_cstrings(argv, argc);
        argv = static_cast<char **>(calloc(2, sizeof(char *)));
        argv[0] = strdup(cmd);
        argv[1] = nullptr;
    }

    // 子进程 exec 失败时通过这个管道把 errno 带回来（成功时因 CLOEXEC 自动关闭，父进程读到 EOF）
    int errpipe[2];
    if (pipe(errpipe) != 0) {
        int e = errno;
        free(cmd);
        free(cwd);
        free_cstrings(argv, argc);
        free_cstrings(envp, envc);
        throw_errno(env, "pipe", e);
        return nullptr;
    }
    // 写端必须 CLOEXEC：exec 成功后它自动关闭，父进程读到 EOF
    if (fcntl(errpipe[1], F_SETFD, FD_CLOEXEC) != 0) {
        int e = errno;
        free(cmd);
        free(cwd);
        free_cstrings(argv, argc);
        free_cstrings(envp, envc);
        throw_errno(env, "pipe", e);
        return nullptr;
    }

    struct winsize ws;
    memset(&ws, 0, sizeof(ws));
    ws.ws_col = static_cast<unsigned short>(cols > 0 ? cols : 80);
    ws.ws_row = static_cast<unsigned short>(rows > 0 ? rows : 24);

    int master = -1;
    pid_t pid = forkpty(&master, nullptr, nullptr, &ws);
    if (pid < 0) {
        int e = errno;
        close(errpipe[0]);
        close(errpipe[1]);
        free(cmd);
        free(cwd);
        free_cstrings(argv, argc);
        free_cstrings(envp, envc);
        throw_errno(env, "forkpty", e);
        return nullptr;
    }

    if (pid == 0) {
        // ---- 子进程。这里只能用 async-signal-safe 的函数，直到 execv。 ----
        close(errpipe[0]);

        // 继承自 Android 运行时的信号 disposition / mask 可能不适合普通 shell
        sigset_t empty;
        sigemptyset(&empty);
        sigprocmask(SIG_SETMASK, &empty, nullptr);
        struct sigaction sa;
        memset(&sa, 0, sizeof(sa));
        sa.sa_handler = SIG_DFL;
        sigaction(SIGPIPE, &sa, nullptr);
        sigaction(SIGINT, &sa, nullptr);
        sigaction(SIGQUIT, &sa, nullptr);
        sigaction(SIGTERM, &sa, nullptr);
        sigaction(SIGHUP, &sa, nullptr);

        // 关掉除 errpipe 写端以外的所有描述符，避免 Java 运行时的 fd 泄漏给 shell
        for (int fd = 3; fd < kMaxFdToClose; fd++) {
            if (fd != errpipe[1]) {
                close(fd);
            }
        }

        // 应用进程的工作目录是 /，对使用者没有意义；进不了指定目录就留在原地。
        // environ 已由系统头文件（unistd.h）以 C 链接声明，这里直接用。
        if (cwd != nullptr && cwd[0] != '\0') {
            (void)chdir(cwd);
        }
        environ = envp;
        execv(cmd, argv);

        int e = errno;
        ssize_t ignored = write(errpipe[1], &e, sizeof(e));
        (void)ignored;
        _exit(127);
    }

    // ---- 父进程 ----
    close(errpipe[1]);
    free(cmd);
    free(cwd);
    free_cstrings(argv, argc);
    free_cstrings(envp, envc);

    int child_errno = 0;
    ssize_t n = read(errpipe[0], &child_errno, sizeof(child_errno));
    close(errpipe[0]);
    if (n == static_cast<ssize_t>(sizeof(child_errno))) {
        close(master);
        kill(pid, SIGKILL);
        waitpid(pid, nullptr, 0);
        throw_errno(env, "exec", child_errno);
        return nullptr;
    }

    jintArray result = env->NewIntArray(2);
    if (result == nullptr) {
        close(master);
        kill(pid, SIGKILL);
        waitpid(pid, nullptr, 0);
        return nullptr;
    }
    jint value[2] = {static_cast<jint>(master), static_cast<jint>(pid)};
    env->SetIntArrayRegion(result, 0, 2, value);
    return result;
}

// void resize(int masterFd, int cols, int rows)
// 设置终端窗口大小；内核会向 slave 的前台进程组投递 SIGWINCH。
extern "C" JNIEXPORT void JNICALL
Java_dev_lanmate_app_core_JniPty_resize(JNIEnv *env, jobject, jint master, jint cols, jint rows) {
    struct winsize ws;
    memset(&ws, 0, sizeof(ws));
    ws.ws_col = static_cast<unsigned short>(cols > 0 ? cols : 80);
    ws.ws_row = static_cast<unsigned short>(rows > 0 ? rows : 24);
    if (ioctl(master, TIOCSWINSZ, &ws) != 0) {
        throw_errno(env, "TIOCSWINSZ", errno);
    }
}

// int waitFor(int pid)
// 阻塞到子进程结束。正常退出返回退出码；被信号终止返回 128 + 信号编号。
extern "C" JNIEXPORT jint JNICALL
Java_dev_lanmate_app_core_JniPty_waitFor(JNIEnv *env, jobject, jint pid) {
    int status = 0;
    pid_t r;
    do {
        r = waitpid(static_cast<pid_t>(pid), &status, 0);
    } while (r < 0 && errno == EINTR);
    if (r < 0) {
        throw_errno(env, "waitpid", errno);
        return -1;
    }
    if (WIFEXITED(status)) {
        return WEXITSTATUS(status);
    }
    if (WIFSIGNALED(status)) {
        return 128 + WTERMSIG(status);
    }
    return 1;
}

// void kill(int pid, int signal, boolean processGroup)
extern "C" JNIEXPORT void JNICALL
Java_dev_lanmate_app_core_JniPty_kill(JNIEnv *, jobject, jint pid, jint sig, jboolean process_group) {
    pid_t target = process_group == JNI_TRUE ? -static_cast<pid_t>(pid) : static_cast<pid_t>(pid);
    kill(target, sig);
}
