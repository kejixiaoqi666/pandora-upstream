package service

// 详情页改成一次保存（plan_save.go）后，原来分块的写入口只剩测试在用：这里按原语义包一层 *Tx，
// 让既有的真 PG 用例继续逐块验证各块的规则（冲突、冻结、发布门槛、审计）。生产代码不调用这些。

import (
	"context"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/catalog/model"
)

type BasicUpdate struct {
	ExpectedRowVersion int64
	Name               string
	Description        *string
}

type ResetUpdate struct {
	ExpectedRowVersion int64
	Enabled            bool
	Price              decimal.Decimal
	Limit              *int
}

type BoostsUpdate struct {
	ExpectedRowVersion int64
	Boosts             []Boost
}

type PricesUpdate struct {
	ExpectedRowVersion int64
	Tiers              []TierChange
	OneTime            *OneTimeInput
}

type PoolsUpdate struct {
	ExpectedRowVersion int64
	PoolIDs            []uuid.UUID
}

type UsageUpdate struct {
	ExpectedRowVersion int64
	Usage              UsageInput
}

// blockTx 是各包装共用的骨架：查乐观锁版本、锁套餐、跑 fn、回详情。
func (s *Service) blockTx(ctx context.Context, planID uuid.UUID, expected int64, fn func(ctx context.Context, cur model.Plan) error) (PlanDetail, error) {
	if err := checkExpected(expected); err != nil {
		return PlanDetail{}, err
	}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		cur, err := s.lockEditablePlan(ctx, planID, expected)
		if err != nil {
			return err
		}
		return fn(ctx, cur)
	})
	if err != nil {
		return PlanDetail{}, catalogErr(err)
	}
	return s.GetPlan(ctx, planID)
}

func (s *Service) UpdateBasic(ctx context.Context, planID uuid.UUID, in BasicUpdate) (PlanDetail, error) {
	fields := map[string]string{}
	prepareBasic(&in.Name, &in.Description, fields)
	if err := invalid(fields); err != nil {
		return PlanDetail{}, err
	}
	return s.blockTx(ctx, planID, in.ExpectedRowVersion, func(ctx context.Context, cur model.Plan) error {
		_, err := s.basicTx(ctx, cur, in.ExpectedRowVersion, in.Name, in.Description)
		return err
	})
}

func (s *Service) UpdateReset(ctx context.Context, planID uuid.UUID, in ResetUpdate) (PlanDetail, error) {
	var reset *ResetInput
	if in.Enabled {
		fields := map[string]string{}
		validateReset(in.Price, in.Limit, fields)
		if err := invalid(fields); err != nil {
			return PlanDetail{}, err
		}
		reset = &ResetInput{Price: in.Price, Limit: in.Limit}
	}
	return s.blockTx(ctx, planID, in.ExpectedRowVersion, func(ctx context.Context, cur model.Plan) error {
		_, err := s.resetTx(ctx, cur, in.ExpectedRowVersion, reset)
		return err
	})
}

func (s *Service) UpdateBoosts(ctx context.Context, planID uuid.UUID, in BoostsUpdate) (PlanDetail, error) {
	return s.blockTx(ctx, planID, in.ExpectedRowVersion, func(ctx context.Context, cur model.Plan) error {
		fields := map[string]string{}
		validateBoosts(cur.Kind, in.Boosts, fields)
		if err := invalid(fields); err != nil {
			return err
		}
		_, err := s.boostsTx(ctx, cur, in.ExpectedRowVersion, in.Boosts)
		return err
	})
}

func (s *Service) UpdatePrices(ctx context.Context, planID uuid.UUID, in PricesUpdate) (PlanDetail, error) {
	return s.blockTx(ctx, planID, in.ExpectedRowVersion, func(ctx context.Context, cur model.Plan) error {
		fields := map[string]string{}
		validatePrices(cur.Kind, in.Tiers, in.OneTime, fields)
		if err := invalid(fields); err != nil {
			return err
		}
		_, err := s.pricesTx(ctx, cur, in.ExpectedRowVersion, in.Tiers, in.OneTime)
		return err
	})
}

func (s *Service) SetPlanPools(ctx context.Context, planID uuid.UUID, in PoolsUpdate) (PlanDetail, error) {
	fields := map[string]string{}
	validatePoolIDs(in.PoolIDs, fields)
	if err := invalid(fields); err != nil {
		return PlanDetail{}, err
	}
	return s.blockTx(ctx, planID, in.ExpectedRowVersion, func(ctx context.Context, cur model.Plan) error {
		_, err := s.poolsTx(ctx, cur, in.ExpectedRowVersion, in.PoolIDs)
		return err
	})
}

// UpdateUsage 按原语义只写草稿版本、不发布（发布另调 PublishVersion）。
func (s *Service) UpdateUsage(ctx context.Context, planID uuid.UUID, in UsageUpdate) (PlanDetail, error) {
	fields := map[string]string{}
	validateUsage(in.Usage, fields)
	if err := invalid(fields); err != nil {
		return PlanDetail{}, err
	}
	return s.blockTx(ctx, planID, in.ExpectedRowVersion, func(ctx context.Context, cur model.Plan) error {
		_, _, err := s.usageTx(ctx, cur, in.ExpectedRowVersion, in.Usage)
		return err
	})
}

func (s *Service) PublishVersion(ctx context.Context, planID, versionID uuid.UUID, expected int64) (PlanDetail, error) {
	if err := checkExpected(expected); err != nil {
		return PlanDetail{}, err
	}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		return s.publishTx(ctx, planID, versionID, expected)
	})
	if err != nil {
		return PlanDetail{}, catalogErr(err)
	}
	return s.GetPlan(ctx, planID)
}
