package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/volcengine/volcengine-go-sdk/service/arkruntime"
	"github.com/volcengine/volcengine-go-sdk/service/arkruntime/model"
	"github.com/volcengine/volcengine-go-sdk/volcengine"
)

// 配置信息
const (
	APIKey     = "bad42eef-f661-49b9-88c0-93cd6f267a28"
	ModelID    = "doubao-seedance-1-0-pro-250528"
	ServerPort = ":8080"
	UploadDir  = "./uploads"
	// 新增：前端文件目录
	FrontendDir = "./frontend"
)

// 任务状态存储
var (
	taskStore = struct {
		sync.RWMutex
		tasks map[string]*VideoTask
	}{
		tasks: make(map[string]*VideoTask),
	}
)

// 自定义错误结构体
type TaskError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// 视频任务结构体
type VideoTask struct {
	TaskID    string               `json:"task_id"`
	Status    string               `json:"status"`
	Progress  int                  `json:"progress"`
	VideoURL  string               `json:"video_url"`
	Error     *TaskError           `json:"error,omitempty"`
	CreatedAt time.Time            `json:"created_at"`
	UpdatedAt time.Time            `json:"updated_at"`
	Prompt    string               `json:"prompt"`
	Request   VideoGenerateRequest `json:"request"`
}

// 视频生成请求参数
type VideoGenerateRequest struct {
	ProductName     string   `json:"product_name" binding:"required"`
	ProductFeatures string   `json:"product_features"`
	Platform        string   `json:"platform" binding:"required,oneof=douyin taobao pinduoduo kuaishou"`
	Style           string   `json:"style" binding:"required,oneof=simple scene function"`
	Duration        int      `json:"duration" binding:"required,min=5,max=30"`
	Script          string   `json:"script" binding:"required"`
	Voice           string   `json:"voice" binding:"required,oneof=female male child robot"`
	Music           string   `json:"music" binding:"required,oneof=light professional promotion"`
	ImageIDs        []string `json:"image_ids"`
}

// 视频生成响应
type VideoGenerateResponse struct {
	Success  bool   `json:"success"`
	TaskID   string `json:"task_id,omitempty"`
	Message  string `json:"message,omitempty"`
	VideoURL string `json:"video_url,omitempty"`
	Progress int    `json:"progress,omitempty"`
	Status   string `json:"status,omitempty"`
}

// 上传图片响应
type UploadImageResponse struct {
	Success bool   `json:"success"`
	ImageID string `json:"image_id,omitempty"`
	Message string `json:"message,omitempty"`
}

func main() {
	// 创建必要目录
	if err := os.MkdirAll(UploadDir, 0755); err != nil {
		log.Fatalf("无法创建上传目录: %v", err)
	}
	// 确保前端目录存在
	if err := os.MkdirAll(FrontendDir, 0755); err != nil {
		log.Fatalf("无法创建前端目录: %v", err)
	}

	r := gin.Default()

	// CORS配置
	r.Use(cors.New(cors.Config{
		AllowOrigins:     []string{"*"},
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Origin", "Content-Type", "Accept"},
		ExposeHeaders:    []string{"Content-Length"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}))

	// 新增：前端静态文件服务
	// 配置前端资源目录
	r.Static("/assets", filepath.Join(FrontendDir, "assets")) // 若有CSS/JS子目录
	// 配置前端HTML文件路由
	r.StaticFile("/", filepath.Join(FrontendDir, "index.html"))
	// 捕获所有其他路由，返回index.html（支持前端路由）
	r.NoRoute(func(c *gin.Context) {
		c.File(filepath.Join(FrontendDir, "index.html"))
	})

	// API路由（保持不变）
	r.POST("/upload-image", uploadImageHandler)
	r.POST("/generate-video", generateVideoHandler)
	r.GET("/check-status/:taskId", checkStatusHandler)

	log.Printf("视频生成服务启动，监听端口 %s", ServerPort)
	log.Printf("前端页面可访问: http://localhost%s", ServerPort)
	log.Fatal(r.Run(ServerPort))
}

// 初始化火山引擎客户端
func initVolcClient() (*arkruntime.Client, error) {
	os.Setenv("ARK_API_KEY", APIKey)
	return arkruntime.NewClientWithApiKey(os.Getenv("ARK_API_KEY")), nil
}

// 上传图片处理
func uploadImageHandler(c *gin.Context) {
	file, _, err := c.Request.FormFile("image")
	if err != nil {
		c.JSON(http.StatusBadRequest, UploadImageResponse{
			Success: false,
			Message: fmt.Sprintf("图片上传失败: %v", err),
		})
		return
	}
	defer file.Close()

	imageID := fmt.Sprintf("img_%d%s", time.Now().UnixNano(), filepath.Ext("image.jpg"))
	filePath := filepath.Join(UploadDir, imageID)

	dst, err := os.Create(filePath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, UploadImageResponse{
			Success: false,
			Message: fmt.Sprintf("无法保存图片: %v", err),
		})
		return
	}
	defer dst.Close()

	if _, err := io.Copy(dst, file); err != nil {
		c.JSON(http.StatusInternalServerError, UploadImageResponse{
			Success: false,
			Message: fmt.Sprintf("图片保存失败: %v", err),
		})
		return
	}

	c.JSON(http.StatusOK, UploadImageResponse{
		Success: true,
		ImageID: imageID,
	})
}

// 生成视频处理
func generateVideoHandler(c *gin.Context) {
	var req VideoGenerateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, VideoGenerateResponse{
			Success: false,
			Message: fmt.Sprintf("参数错误: %v", err),
		})
		return
	}

	taskID := fmt.Sprintf("task_%d", time.Now().UnixNano())
	prompt := buildPrompt(req)

	taskStore.Lock()
	taskStore.tasks[taskID] = &VideoTask{
		TaskID:    taskID,
		Status:    "pending",
		Progress:  0,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
		Prompt:    prompt,
		Request:   req,
	}
	taskStore.Unlock()

	go processVideoGeneration(taskID, prompt)

	c.JSON(http.StatusOK, VideoGenerateResponse{
		Success:  true,
		TaskID:   taskID,
		Status:   "pending",
		Progress: 0,
	})
}

// 处理视频生成逻辑
func processVideoGeneration(taskID, prompt string) {
	updateTaskStatus(taskID, "processing", 10, "", nil)

	client, err := initVolcClient()
	if err != nil {
		errMsg := fmt.Sprintf("初始化客户端失败: %v", err)
		log.Print(errMsg)
		updateTaskStatus(taskID, "failed", 0, "", &TaskError{
			Code:    "CLIENT_INIT_ERROR",
			Message: errMsg,
		})
		return
	}

	ctx := context.Background()

	createReq := model.CreateContentGenerationTaskRequest{
		Model: ModelID,
		Content: []*model.CreateContentGenerationContentItem{
			{
				Type: model.ContentGenerationContentItemTypeText,
				Text: volcengine.String(prompt),
			},
		},
	}

	createResp, err := client.CreateContentGenerationTask(ctx, createReq)
	if err != nil {
		errMsg := fmt.Sprintf("创建任务失败: %v", err)
		log.Print(errMsg)
		updateTaskStatus(taskID, "failed", 0, "", &TaskError{
			Code:    "CREATE_TASK_ERROR",
			Message: errMsg,
		})
		return
	}

	volcTaskID := createResp.ID
	log.Printf("火山引擎任务ID: %s，本地任务ID: %s", volcTaskID, taskID)
	updateTaskStatus(taskID, "processing", 30, "", nil)

	// 轮询查询任务状态
	for {
		getReq := model.GetContentGenerationTaskRequest{ID: volcTaskID}
		getResp, err := client.GetContentGenerationTask(ctx, getReq)
		if err != nil {
			errMsg := fmt.Sprintf("查询任务状态失败: %v", err)
			log.Print(errMsg)
			updateTaskStatus(taskID, "failed", 0, "", &TaskError{
				Code:    "QUERY_TASK_ERROR",
				Message: errMsg,
			})
			return
		}

		switch getResp.Status {
		case "pending":
			updateTaskStatus(taskID, "processing", 30, "", nil)
		case "running":
			updateTaskStatus(taskID, "processing", 60, "", nil)
		case "succeeded":
			// 直接使用字符串，不进行解引用操作
			updateTaskStatus(taskID, "succeeded", 100, getResp.Content.VideoURL, nil)
			return
		case "failed":
			// 避免使用SDK的错误类型，直接构建错误信息
			errMsg := fmt.Sprintf("任务执行失败: %v", getResp.Error)
			updateTaskStatus(taskID, "failed", 0, "", &TaskError{
				Code:    "TASK_FAILED",
				Message: errMsg,
			})
			return
		default:
			updateTaskStatus(taskID, getResp.Status, 50, "", nil)
		}

		time.Sleep(10 * time.Second)
	}
}

// 更新任务状态
func updateTaskStatus(taskID, status string, progress int, videoURL string, err *TaskError) {
	taskStore.Lock()
	defer taskStore.Unlock()

	if task, exists := taskStore.tasks[taskID]; exists {
		task.Status = status
		task.Progress = progress
		task.UpdatedAt = time.Now()
		if videoURL != "" {
			task.VideoURL = videoURL
		}
		if err != nil {
			task.Error = err
		}
		log.Printf("任务 %s 状态更新: %s, 进度: %d%%", taskID, status, progress)
	}
}

// 检查任务状态
func checkStatusHandler(c *gin.Context) {
	taskID := c.Param("taskId")

	taskStore.RLock()
	task, exists := taskStore.tasks[taskID]
	taskStore.RUnlock()

	if !exists {
		c.JSON(http.StatusNotFound, VideoGenerateResponse{
			Success: false,
			Message: "任务不存在",
		})
		return
	}

	response := VideoGenerateResponse{
		Success:  true,
		TaskID:   task.TaskID,
		Status:   task.Status,
		Progress: task.Progress,
		VideoURL: task.VideoURL,
	}

	if task.Status == "failed" && task.Error != nil {
		response.Success = false
		response.Message = fmt.Sprintf("错误: %s - %s", task.Error.Code, task.Error.Message)
	}

	c.JSON(http.StatusOK, response)
}

// 构建视频生成提示词
func buildPrompt(req VideoGenerateRequest) string {
	prompt := fmt.Sprintf("展示一款%s产品，%s。", req.ProductName, req.ProductFeatures)

	switch req.Style {
	case "scene":
		prompt += " 展示产品的使用场景，环境真实自然。"
	case "function":
		prompt += " 突出产品的功能特点和细节，展示使用方法。"
	default:
		prompt += " 清晰展示产品外观和细节，画面简洁。"
	}

	prompt += fmt.Sprintf(" 视频旁白: \"%s\"", req.Script)
	prompt += fmt.Sprintf(" --wm true --dur %d", req.Duration)

	aspectRatio := "1:1"
	if req.Platform == "douyin" || req.Platform == "kuaishou" {
		aspectRatio = "9:16"
	}
	prompt += fmt.Sprintf(" --ar %s", aspectRatio)
	prompt += fmt.Sprintf(" --voice %s --music %s", req.Voice, req.Music)

	if len(req.ImageIDs) > 0 {
		prompt += " 使用以下图片作为素材: "
		for _, imgID := range req.ImageIDs {
			imgPath := fmt.Sprintf("file://%s", filepath.Join(UploadDir, imgID))
			prompt += fmt.Sprintf("<%s> ", imgPath)
		}
	}

	return prompt
}
