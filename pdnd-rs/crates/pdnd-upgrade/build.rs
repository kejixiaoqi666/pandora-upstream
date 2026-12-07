//! 把 Go 版的发版公钥目录 `pdnd/upgrade/keys/*.pub` 编进二进制（同 Go 的 go:embed），两版信任同一组公钥。

use std::fmt::Write as _;
use std::path::PathBuf;

fn main() {
    let manifest = PathBuf::from(std::env::var("CARGO_MANIFEST_DIR").unwrap());
    let dir = manifest.join("../../../pdnd/upgrade/keys");
    println!("cargo:rerun-if-changed={}", dir.display());
    let mut names: Vec<PathBuf> = std::fs::read_dir(&dir)
        .map(|rd| {
            rd.filter_map(Result::ok)
                .map(|e| e.path())
                .filter(|p| p.extension().is_some_and(|x| x == "pub"))
                .collect()
        })
        .unwrap_or_default();
    names.sort();
    let mut out = String::from("&[\n");
    for p in &names {
        println!("cargo:rerun-if-changed={}", p.display());
        let name = p.file_name().unwrap().to_string_lossy();
        let abs = p.canonicalize().unwrap();
        writeln!(out, "    ({name:?}, include_str!({:?})),", abs.display()).unwrap();
    }
    out.push(']');
    let dst = PathBuf::from(std::env::var("OUT_DIR").unwrap()).join("builtin_keys.rs");
    std::fs::write(dst, out).unwrap();
}
