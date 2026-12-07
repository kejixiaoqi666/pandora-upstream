//! 多面板视图的防御层委托（同 Go `ScopedCore` 的 DrainDefenseWindow / ApplyPanelDefense / ApplyPanelRules）：
//! 取数方名带面板前缀；窗口只留本面板入站的桶并还原 tag，没有入站标签的桶保留；单面板原样转交。

use super::*;
use crate::ScopedKernel;
use crate::kernel::DefenseBucket;

fn b(inbound: &str) -> DefenseBucket {
    DefenseBucket {
        source: "198.51.100.1".into(),
        count: 1,
        inbound: inbound.into(),
        ..DefenseBucket::default()
    }
}

fn shared() -> (FakeKernel, Arc<Mutex<FakeKernel>>) {
    let k = FakeKernel::default();
    {
        let mut s = k.st();
        s.defense_on = true;
        s.defense_windows.push_back(DefenseWindow {
            buckets: vec![b("abcd1234/a"), b("ffff0000/b"), b("")],
            ..DefenseWindow::default()
        });
    }
    (k.clone(), Arc::new(Mutex::new(k)))
}

#[test]
fn scoped_drain_keeps_own_buckets_and_prefixes_consumer() {
    let (k, inner) = shared();
    let mut v = ScopedKernel::scoped(inner, "abcd1234/".into());
    let w = v.drain_defense("s").unwrap();
    let got: Vec<&str> = w.buckets.iter().map(|b| b.inbound.as_str()).collect();
    assert_eq!(got, ["a", ""], "别的面板的入站不外泄，监听层的桶保留");
    v.apply_panel_defense("s", &PanelDefenseSettings::default());
    v.apply_panel_rules("s", &PanelDefenseRules::default());
    let s = k.st();
    assert_eq!(s.defense_drains, ["abcd1234/s"]);
    assert_eq!(s.defense_settings[0].0, "abcd1234/s");
    assert_eq!(s.defense_rules[0].0, "abcd1234/s");
}

#[test]
fn whole_passes_defense_through() {
    let (k, inner) = shared();
    let mut v = ScopedKernel::whole(inner);
    let w = v.drain_defense("s").unwrap();
    assert_eq!(w.buckets.len(), 3);
    assert_eq!(w.buckets[0].inbound, "abcd1234/a");
    assert_eq!(k.st().defense_drains, ["s"]);
}
