//! 进程全局分配器（仅 Linux）：大块（≥ [`BIG`]）直接 mmap / munmap，其余仍交给系统分配器。
//!
//! 原因：musl 静态构建链接的是 Zig 的 libc malloc，它的 `calloc` 是 `malloc` 后整块 `memset`。
//! quinn 每个 QUIC 端点启动时就 `vec![0; 1472 × 64（GRO 段）× 32（批）]`，约 2.9 MB，
//! 整块写零让这些页一开机就全部常驻（48 节点量级约 40 MB）。直接 mmap 的匿名页天然为零，
//! 只有内核真把包写进去的页才占内存。Zig 自己对 ≥32 KiB 的块本来也是逐次 mmap，
//! 所以这里只改变「清零不再触碰整块」这一点，分配与释放的系统调用次数不变。

use std::alloc::{GlobalAlloc, Layout, System};
use std::ptr;

/// 走直接映射的门槛：远大于 Zig 自己的直接映射门槛（32 KiB），只接住少数开机大缓冲与大 Vec。
const BIG: usize = 256 * 1024;
/// mmap 保证的对齐；更大的对齐要求仍走系统分配器。
const PAGE: usize = 4096;

pub(crate) struct Alloc;

fn big(size: usize, align: usize) -> bool {
    size >= BIG && align <= PAGE
}

// 大块路径都放进不内联的冷函数：分配点遍布全程序，内联进去会让二进制胀几百 KB。

/// 映射一段匿名私有内存；失败返回空指针（由调用方按分配失败处理）。
#[cold]
#[inline(never)]
fn map(size: usize) -> *mut u8 {
    // SAFETY: 匿名私有映射，不涉及已有内存。
    let p = unsafe {
        libc::mmap(
            ptr::null_mut(),
            size,
            libc::PROT_READ | libc::PROT_WRITE,
            libc::MAP_PRIVATE | libc::MAP_ANONYMOUS,
            -1,
            0,
        )
    };
    if p == libc::MAP_FAILED {
        ptr::null_mut()
    } else {
        p.cast()
    }
}

/// 释放 [`map`] 得到的映射。
#[cold]
#[inline(never)]
unsafe fn unmap(p: *mut u8, size: usize) {
    // SAFETY: p 是 map 返回的、长度为 size 的映射。
    unsafe { libc::munmap(p.cast(), size) };
}

/// 改大小：两头都是大块用 mremap（内核搬页表，不拷数据）；跨门槛就新开、拷贝、释放旧块。
#[cold]
#[inline(never)]
unsafe fn remap(p: *mut u8, l: Layout, new: usize) -> *mut u8 {
    if big(l.size(), l.align()) && big(new, l.align()) {
        // SAFETY: p 是长度为 l.size() 的映射。
        let q = unsafe { libc::mremap(p.cast(), l.size(), new, libc::MREMAP_MAYMOVE) };
        return if q == libc::MAP_FAILED {
            ptr::null_mut()
        } else {
            q.cast()
        };
    }
    // SAFETY: new 非零、对齐沿用原 layout（GlobalAlloc::realloc 的前置条件）。
    let nl = unsafe { Layout::from_size_align_unchecked(new, l.align()) };
    let q = unsafe { Alloc.alloc(nl) };
    if !q.is_null() {
        unsafe {
            ptr::copy_nonoverlapping(p, q, l.size().min(new));
            Alloc.dealloc(p, l);
        }
    }
    q
}

// 四个入口也不内联：分配点遍布全程序，内联分流判断会让 .text 胀约 600 KB；一次普通调用与默认分配器相同。
// SAFETY: 大块与小块按 (size, align) 分流，同一块的分配、改大小、释放走同一条路
// （GlobalAlloc 约定 dealloc / realloc 拿到的 layout 与分配时一致）。
unsafe impl GlobalAlloc for Alloc {
    #[inline(never)]
    unsafe fn alloc(&self, l: Layout) -> *mut u8 {
        if big(l.size(), l.align()) {
            map(l.size())
        } else {
            unsafe { System.alloc(l) }
        }
    }

    #[inline(never)]
    unsafe fn alloc_zeroed(&self, l: Layout) -> *mut u8 {
        // 新映射的匿名页内核保证为零，不再写一遍
        if big(l.size(), l.align()) {
            map(l.size())
        } else {
            unsafe { System.alloc_zeroed(l) }
        }
    }

    #[inline(never)]
    unsafe fn dealloc(&self, p: *mut u8, l: Layout) {
        if big(l.size(), l.align()) {
            unsafe { unmap(p, l.size()) }
        } else {
            unsafe { System.dealloc(p, l) }
        }
    }

    #[inline(never)]
    unsafe fn realloc(&self, p: *mut u8, l: Layout, new: usize) -> *mut u8 {
        if big(l.size(), l.align()) || big(new, l.align()) {
            unsafe { remap(p, l, new) }
        } else {
            unsafe { System.realloc(p, l, new) }
        }
    }
}
