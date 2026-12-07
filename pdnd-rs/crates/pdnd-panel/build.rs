// 从仓库里同一份 proto 生成代码（与 Go 两端共用一个契约来源），用 protox 编译，不依赖本机 protoc。
fn main() -> Result<(), Box<dyn std::error::Error>> {
    let root = "../../../proto";
    let file = format!("{root}/pandora/node/v1/node.proto");
    println!("cargo:rerun-if-changed={file}");
    let fds = protox::compile([&file], [root])?;
    tonic_prost_build::configure()
        .build_server(false)
        .compile_fds(fds)?;
    Ok(())
}
