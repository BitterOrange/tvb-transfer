import com.android.build.api.variant.HostTestBuilder

plugins {
    alias(libs.plugins.android.application)
}

// Release signing material and the server never live in the repository. Each value
// comes from an environment variable or from ~/.gradle/gradle.properties.
fun privateValue(environment: String, property: String): String? =
    providers.environmentVariable(environment).orElse(providers.gradleProperty(property)).orNull
        ?.takeIf { it.isNotBlank() }

val keystorePath = privateValue("LIVE_LAUNCHER_KEYSTORE", "liveLauncher.keystore")
val keystorePassword = privateValue("LIVE_LAUNCHER_KEYSTORE_PASSWORD", "liveLauncher.keystorePassword")
val signingAlias = privateValue("LIVE_LAUNCHER_KEY_ALIAS", "liveLauncher.keyAlias")
val signingPassword = privateValue("LIVE_LAUNCHER_KEY_PASSWORD", "liveLauncher.keyPassword") ?: keystorePassword
val canSignRelease = keystorePath != null && keystorePassword != null && signingAlias != null

// The only server this app talks to. The message leaves the value out, because
// build logs are public.
val origin = privateValue("LIVE_LAUNCHER_ORIGIN", "liveLauncher.origin") ?: "tvb.example.com:8443"
val label = "[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?"
val originPattern = Regex("""$label(\.$label)*(:(\d{1,5}))?""")
if (originPattern.matchEntire(origin)?.let { it.groupValues[5].ifEmpty { "443" }.toInt() in 1..65535 } != true) {
    throw GradleException("liveLauncher.origin must look like tvb.example.com:8443, in lower case and without https://")
}

// The release workflow passes the version of the tag. The code follows from the
// name, so that a newer version always installs over an older one.
val appVersion = providers.gradleProperty("liveLauncher.version").getOrElse("1.0.0")
val appVersionCode = Regex("""(\d{1,3})\.(\d{1,3})\.(\d{1,3})""").matchEntire(appVersion)
    ?.destructured?.let { (major, minor, patch) -> major.toInt() * 1_000_000 + minor.toInt() * 1_000 + patch.toInt() }
    ?: throw GradleException("liveLauncher.version must look like 1.2.3, each number at most 999")

android {
    namespace = "io.github.bitterorange.livelauncher"
    compileSdk = 37

    defaultConfig {
        applicationId = "io.github.bitterorange.livelauncher"
        minSdk = 34
        targetSdk = 36
        versionCode = appVersionCode
        versionName = appVersion
        buildConfigField("String", "ORIGIN", "\"$origin\"")
        manifestPlaceholders["origin"] = origin
    }

    signingConfigs {
        if (canSignRelease) {
            create("release") {
                storeFile = file(keystorePath!!)
                storePassword = keystorePassword
                keyAlias = signingAlias
                keyPassword = signingPassword
            }
        }
    }

    buildTypes {
        debug {
            applicationIdSuffix = ".debug"
            // The debug build must never become a HOME candidate next to the
            // installed release build.
            manifestPlaceholders["homeCategory"] = "android.intent.category.LAUNCHER"
        }
        release {
            isMinifyEnabled = false
            manifestPlaceholders["homeCategory"] = "android.intent.category.HOME"
            signingConfig = signingConfigs.findByName("release")
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    buildFeatures {
        buildConfig = true
    }

    testOptions {
        unitTests.isIncludeAndroidResources = true
    }

    lint {
        abortOnError = true
        warningsAsErrors = false
    }
}

// Only the release manifest declares HOME, so its tests have to run as well.
androidComponents {
    beforeVariants(selector().withBuildType("release")) {
        it.hostTests[HostTestBuilder.UNIT_TEST_TYPE]?.enable = true
    }
}

val requireReleaseSigning = tasks.register("requireReleaseSigning") {
    val ready = canSignRelease
    doLast {
        if (!ready) {
            throw GradleException(
                "Release signing is not configured. Set LIVE_LAUNCHER_KEYSTORE, " +
                    "LIVE_LAUNCHER_KEYSTORE_PASSWORD and LIVE_LAUNCHER_KEY_ALIAS (see android/README.md).",
            )
        }
    }
}
tasks.matching { it.name == "packageRelease" || it.name == "signReleaseBundle" }.configureEach {
    dependsOn(requireReleaseSigning)
}

dependencies {
    implementation(libs.androidx.activity)
    implementation(libs.media3.exoplayer)
    implementation(libs.media3.exoplayer.hls)
    implementation(libs.media3.datasource.okhttp)
    implementation(libs.media3.ui)
    implementation(libs.okhttp)
    implementation(libs.zxing.core)

    testImplementation(libs.junit)
    testImplementation(libs.robolectric)
    testImplementation(libs.media3.test.utils)
    testImplementation(libs.okhttp.tls)
    testImplementation(libs.okhttp.mockwebserver)
}
