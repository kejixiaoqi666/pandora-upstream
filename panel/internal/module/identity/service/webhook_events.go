package service

import "github.com/aegispanel/aegis/internal/pkg/webhookevents"

// UseWebhookEvents 注入插件事件口（webhook 模块实现，见 internal/pkg/webhookevents）。
func (s *Service) UseWebhookEvents(p webhookevents.Emitter) { s.events = p }
