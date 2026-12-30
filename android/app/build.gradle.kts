import com.android.build.api.variant.HostTestBuilder

plugins {
    alias(libs.plugins.android.application)
}

// Release signing material never lives in the repository. Each value comes from
// an environment variable or from ~/.gradle/gradle.properties.
fun signingValue(environment: String, property: String): String? =
    providers.environmentVariable(environment).orElse(providers.gradleProperty(property)).orNull
        ?.takeIf { it.isNotBlank() }

val keystorePath = signingValue("LIVE_LAUNCHER_KEYSTORE", "liveLauncher.keystore")
val keystorePassword = signingValue("LIVE_LAUNCHER_KEYSTORE_PASSWORD", "liveLauncher.keystorePassword")
val signingAlias = signingValue("LIVE_LAUNCHER_KEY_ALIAS", "liveLauncher.keyAlias")
val signingPassword = signingValue("LIVE_LAUNCHER_KEY_PASSWORD", "liveLauncher.keyPassword") ?: keystorePassword
val canSignRelease = keystorePath != null && keystorePassword != null && signingAlias != null

android {
    namespace = "io.github.bitterorange.livelauncher"
    compileSdk = 37

    defaultConfig {
        applicationId = "io.github.bitterorange.livelauncher"
        minSdk = 34
        targetSdk = 36
        versionCode = 1
        versionName = "1.0.0"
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

    testImplementation(libs.junit)
    testImplementation(libs.robolectric)
    testImplementation(libs.media3.test.utils)
    testImplementation(libs.okhttp.tls)
    testImplementation(libs.okhttp.mockwebserver)
}
