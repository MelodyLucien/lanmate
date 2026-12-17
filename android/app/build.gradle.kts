import org.jetbrains.kotlin.gradle.tasks.KotlinCompile
import java.util.Base64
import java.util.Properties

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
    id("org.jetbrains.kotlin.plugin.compose")
}

android {
    namespace = "dev.lanmate.app"
    compileSdk = 34
    // 固定 NDK 版本，保证 pty JNI 库在各机器上构建一致
    ndkVersion = "27.3.13750724"

    defaultConfig {
        applicationId = "dev.lanmate.app"
        minSdk = 26
        targetSdk = 34
        versionCode = 1
        versionName = "0.1.0"
        // universal APK：真机（arm64 / armv7）与模拟器（x86 / x86_64）都覆盖
        ndk {
            abiFilters += listOf("arm64-v8a", "armeabi-v7a", "x86_64", "x86")
        }
        externalNativeBuild {
            cmake {
                arguments += listOf("-DANDROID_STL=none")
                cppFlags += listOf("-Wall", "-Werror")
            }
        }
    }

    externalNativeBuild {
        cmake {
            path = file("src/main/cpp/CMakeLists.txt")
            version = "3.22.1"
        }
    }

    // 发布签名：优先级 android/keystore.properties > 环境变量（CI secrets）> debug 签名。
    // 正式发布在 CI 里提供 LANMATE_KEYSTORE_BASE64 等环境变量。
    val keystoreProperties = file("keystore.properties")
    // secrets 未配置时 GitHub 传的是空串而非 null，必须按空白过滤
    val envKeystore = System.getenv("LANMATE_KEYSTORE_BASE64")?.takeIf { it.isNotBlank() }
    val envPassword = System.getenv("LANMATE_KEYSTORE_PASSWORD")?.takeIf { it.isNotBlank() }
    val envAlias = System.getenv("LANMATE_KEY_ALIAS")?.takeIf { it.isNotBlank() }
    val envKeyPassword = System.getenv("LANMATE_KEY_PASSWORD")?.takeIf { it.isNotBlank() }
    signingConfigs {
        if (keystoreProperties.exists()) {
            val props = Properties().apply { keystoreProperties.inputStream().use { load(it) } }
            create("release") {
                storeFile = file(props.getProperty("storeFile"))
                storePassword = props.getProperty("storePassword")
                keyAlias = props.getProperty("keyAlias")
                keyPassword = props.getProperty("keyPassword")
            }
        } else if (envKeystore != null && envPassword != null && envAlias != null && envKeyPassword != null) {
            val ksDir = layout.buildDirectory.dir("release-keystore").get().asFile.apply { mkdirs() }
            val ksFile = File(ksDir, "lanmate-release.jks")
            ksFile.writeBytes(Base64.getDecoder().decode(envKeystore))
            create("release") {
                storeFile = ksFile
                storePassword = envPassword
                keyAlias = envAlias
                keyPassword = envKeyPassword
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = false
            signingConfig = signingConfigs.findByName("release") ?: signingConfigs.getByName("debug")
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_1_8
        targetCompatibility = JavaVersion.VERSION_1_8
    }
    kotlinOptions {
        jvmTarget = "1.8"
    }
    buildFeatures {
        compose = true
        buildConfig = true
    }
    packaging {
        // MINA 的几个 jar 都带 META-INF 下的许可证文件，避免打包冲突
        resources {
            excludes += setOf(
                "META-INF/LICENSE*", "META-INF/NOTICE*", "META-INF/DEPENDENCIES",
                "META-INF/INDEX.LIST", "META-INF/AL2.0", "META-INF/LGPL2.1",
                "META-INF/*.kotlin_module", "META-INF/versions/9/OSGI-INF/MANIFEST.MF",
            )
        }
    }
    testOptions {
        unitTests.isReturnDefaultValues = true
    }
}

dependencies {
    // SSH 服务端：core（会话/认证）+ sftp 子系统
    implementation("org.apache.sshd:sshd-core:2.20.1")
    implementation("org.apache.sshd:sshd-sftp:2.20.1")
    implementation("org.apache.sshd:sshd-mina:2.20.1")
    // FTP 共享（电脑资源管理器直接访问 ftp://手机IP:2122）
    implementation("org.apache.ftpserver:ftpserver-core:1.2.0")
    implementation("org.slf4j:slf4j-api:2.0.16")

    implementation("androidx.core:core-ktx:1.13.1")
    implementation("androidx.activity:activity-compose:1.9.3")
    val composeBom = platform("androidx.compose:compose-bom:2024.12.01")
    implementation(composeBom)
    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.compose.ui:ui-tooling-preview")
    debugImplementation("androidx.compose.ui:ui-tooling")

    testImplementation("junit:junit:4.13.2")
    // JVM 单测里用真实的 org.json 实现替代 android.jar 中的桩
    testImplementation("org.json:json:20240303")
    testImplementation("org.slf4j:slf4j-simple:2.0.16")
    // FTP 集成测试的客户端
    testImplementation("commons-net:commons-net:3.11.0")
}

// 把 pty JNI 库也编译一份到本机（glibc），供 JVM 单测在不接设备时验证 shell 通道
val hostPtyDir = layout.buildDirectory.dir("host-pty")
val buildHostPty by tasks.registering(Exec::class) {
    group = "verification"
    description = "Compiles the pty JNI library for the host so JVM unit tests can exercise real ptys."
    val javaHome = System.getProperty("java.home")
    inputs.files(file("src/main/cpp/lanmate_pty.cpp"))
    outputs.dir(hostPtyDir)
    doFirst { hostPtyDir.get().asFile.mkdirs() }
    val libName = if (System.getProperty("os.name").lowercase().contains("mac")) "liblanmatepty.dylib" else "liblanmatepty.so"
    commandLine(
        "g++", "-shared", "-fPIC", "-O2", "-std=c++17", "-Wall",
        "-I" + file("src/main/cpp").absolutePath,
        "-I$javaHome/include", "-I$javaHome/include/linux", "-I$javaHome/include/darwin",
        file("src/main/cpp/lanmate_pty.cpp").absolutePath,
        "-o", hostPtyDir.get().file(libName).asFile.absolutePath,
        "-lutil",
    )
}

tasks.withType<Test>().configureEach {
    dependsOn(buildHostPty)
    systemProperty("lanmate.hostPtyDir", hostPtyDir.get().asFile.absolutePath)
    // JniPty 在桌面 JVM 上需要用反射给 FileDescriptor 设 fd
    jvmArgs("--add-opens", "java.base/java.io=ALL-UNNAMED")
    // FTPServer 的登录限制排查需要 debug 级日志
    systemProperty("org.slf4j.simpleLogger.defaultLogLevel", "trace")
}

// 在桌面 JVM 上跑一个「伪手机」（完整 SSH 服务端），供 Go 桌面端做端到端联调：
//   ./gradlew :app:runFakePhone --args="14422"
// AGP 没有 Gradle 原生 test SourceSet，手动拼 classpath：依赖 + 主代码 + 测试代码。
val runFakePhone by tasks.registering(JavaExec::class) {
    group = "verification"
    description = "Runs the full LanMate SSH server on the desktop JVM for manual end-to-end tests."
    classpath = files(
        configurations["debugUnitTestRuntimeClasspath"],
        layout.buildDirectory.dir("tmp/kotlin-classes/debug"),
        layout.buildDirectory.dir("tmp/kotlin-classes/debugUnitTest"),
    )
    mainClass.set("dev.lanmate.app.tools.FakePhoneServerKt")
    dependsOn(buildHostPty, tasks.named("compileDebugUnitTestKotlin"))
    systemProperty("fake.phone.dir", layout.buildDirectory.dir("fake-phone").get().asFile.absolutePath)
    systemProperty("lanmate.hostPtyDir", hostPtyDir.get().asFile.absolutePath)
    jvmArgs("--add-opens", "java.base/java.io=ALL-UNNAMED")
}

tasks.withType<KotlinCompile>().configureEach {
    // 不用 -Xjdk-release：它需要显式 JDK home；Android 的 API 面本来就由 android.jar 限定
    kotlinOptions {
        jvmTarget = "1.8"
    }
}
