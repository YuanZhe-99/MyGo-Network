plugins {
    id("com.android.application") version "9.5.3"
}

android {
    namespace = "dev.mygo"
    compileSdk = 36

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    defaultConfig {
        applicationId = "dev.mygo.instrumentation"
        minSdk = 30
        targetSdk = 36
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }

    sourceSets {
        getByName("main").kotlin.setSrcDirs(listOf("../android"))
        getByName("androidTest").kotlin.setSrcDirs(listOf("../androidTest"))
    }
}

dependencies {
    androidTestImplementation("androidx.test:runner:1.7.0")
    androidTestImplementation("junit:junit:4.13.2")
}
