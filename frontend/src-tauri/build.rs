fn main() {
    // The two Swift entry points in `gen/apple/Sources/aether/Automation.swift`
    // live in the *app* target, not in this crate. Tauri builds the iOS library
    // with `cargo build --lib`, and this crate's `crate-type` includes `cdylib`,
    // so the linker resolves everything eagerly and fails on symbols the app is
    // going to provide:
    //
    //   Undefined symbols for architecture arm64:
    //     "_aether_ios_open_url", referenced from: aether_lib::ios::ffi::open_url
    //
    // `-U` marks exactly those two as resolved at load time, when the dylib is
    // inside the app that defines them. Named individually rather than reaching
    // for `-undefined dynamic_lookup`, which would let *any* typo through to a
    // runtime crash instead of a build error.
    //
    // Emitted here rather than from `.cargo/config.toml`, because Tauri sets
    // RUSTFLAGS in the environment and that silently overrides the config
    // file's `target.*.rustflags` — the flags simply never reached the linker.
    if std::env::var("TARGET")
        .unwrap_or_default()
        .contains("apple-ios")
    {
        println!("cargo:rustc-link-arg=-Wl,-U,_aether_ios_open_url");
        println!("cargo:rustc-link-arg=-Wl,-U,_aether_ios_run_shortcut");
    }
    tauri_build::build()
}
