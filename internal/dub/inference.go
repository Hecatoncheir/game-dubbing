package dub

import (
	"context"
	"fmt"
	"slices"
	"time"

	"game-dubbing/internal/models"
	ort "github.com/yalue/onnxruntime_go"
)

// Буферы входных тензоров живут до завершения вызова ONNX Runtime.
type tensorInput func() (ort.Value, error)

func tensor[T ort.TensorData](data []T, dims ...int64) tensorInput {
	return func() (ort.Value, error) {
		return ort.NewTensor(ort.Shape(dims), data)
	}
}

// Все используемые графы возвращают один запрошенный тензор float32.
func infer(ctx context.Context, session *ort.DynamicAdvancedSession, args ...tensorInput) ([]float32, error) {
	var result []float32
	err := models.RunInference(ctx, "ONNX Runtime", 5*time.Minute, func(call context.Context) error {
		var err error
		result, err = runGraph(call, session, args)
		return err
	})
	return result, err
}

func runGraph(ctx context.Context, session *ort.DynamicAdvancedSession, args []tensorInput) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	inputs := make([]ort.Value, 0, len(args))
	for _, arg := range args {
		t, err := arg()
		if err != nil {
			return nil, err
		}
		defer t.Destroy()
		inputs = append(inputs, t)
	}
	options, err := ort.NewRunOptions()
	if err != nil {
		return nil, err
	}
	defer options.Destroy()
	if models.DeviceFrom(ctx) == models.GPU {
		if err := options.AddRunConfigEntry("memory.enable_memory_arena_shrinkage", "gpu:0"); err != nil {
			return nil, err
		}
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		options.Terminate()
		close(done)
	})
	defer func() {
		if !stop() {
			<-done
		}
	}()
	output := []ort.Value{nil}
	if err := session.RunWithOptions(inputs, output, options); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, speechMemoryError(ctx, err)
	}
	defer output[0].Destroy()
	value, ok := output[0].(*ort.Tensor[float32])
	if !ok {
		return nil, fmt.Errorf("неожиданный тип тензора %T", output[0])
	}
	return slices.Clone(value.GetData()), nil
}
