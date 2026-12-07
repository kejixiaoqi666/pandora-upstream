// 改自 shoes 0.3.2 `crypto/crypto_reader_writer.rs`（MIT，见 LICENSE）：只留 REALITY 与 rustls 服务端两种。

use std::io::{self, BufRead, Read, Write};

use crate::reality::{RealityReader, RealityWriter};

pub enum CryptoReader<'a> {
    Reality(RealityReader<'a>),
    Rustls(rustls::Reader<'a>),
}

impl Read for CryptoReader<'_> {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        match self {
            CryptoReader::Reality(r) => r.read(buf),
            CryptoReader::Rustls(r) => r.read(buf),
        }
    }
}

impl BufRead for CryptoReader<'_> {
    fn fill_buf(&mut self) -> io::Result<&[u8]> {
        match self {
            CryptoReader::Reality(r) => r.fill_buf(),
            CryptoReader::Rustls(r) => r.fill_buf(),
        }
    }

    fn consume(&mut self, amt: usize) {
        match self {
            CryptoReader::Reality(r) => r.consume(amt),
            CryptoReader::Rustls(r) => r.consume(amt),
        }
    }
}

pub enum CryptoWriter<'a> {
    Reality(RealityWriter<'a>),
    Rustls(rustls::Writer<'a>),
}

impl Write for CryptoWriter<'_> {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        match self {
            CryptoWriter::Reality(w) => w.write(buf),
            CryptoWriter::Rustls(w) => w.write(buf),
        }
    }

    fn flush(&mut self) -> io::Result<()> {
        match self {
            CryptoWriter::Reality(w) => w.flush(),
            CryptoWriter::Rustls(w) => w.flush(),
        }
    }
}
