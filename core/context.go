package core

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"
)

type TaskContext struct {
	log          CtxLogger
	byteDown     int64
	byteUp       int64
	timeDown     time.Duration
	timeUp       time.Duration
	secStart     int64
	secEnd       int64
	parallelism  int
	failedTask   int
	invalidTask  int
	totalTask    int
	waitTask     int
	doneTask     int
	imgTotal     int64
	imgDone      int64
	statChan     chan int
	Cache        *LocalCache
	Temp         *LocalTemp
	History      *History
	CompMeta     *CompressionMetadata
	SingleWriter *SingleFileWriter
	SquashfsTar  *SquashfsTar
	squashfsLock sync.Mutex
	Context      context.Context
	CancelFunc   context.CancelFunc
	Notify       Notify
	DockerTarget string
}

func NewTaskContext(log CtxLogger, lc *LocalCache, lt *LocalTemp) *TaskContext {
	return &TaskContext{
		log:      log,
		statChan: make(chan int, 1),
		Cache:    lc,
		Temp:     lt,
	}
}

func (t *TaskContext) GetLogger() CtxLogger {
	return t.log
}

func (t *TaskContext) Info(logStr string) {
	t.log.Info(logStr)
}

func (t *TaskContext) Debug(logStr string) {
	t.log.Debug(logStr)
}

func (t *TaskContext) Error(logStr string) {
	t.log.Error(logStr)
}

func (t *TaskContext) Errorf(format string, args ...interface{}) error {
	return t.log.Errorf(format, args...)
}

func (t *TaskContext) StatDown(size int64, duration time.Duration) {
	t.statChan <- 1
	defer func() {
		<-t.statChan
	}()
	t.byteDown = t.byteDown + size
	t.timeDown = t.timeDown + duration
}

func (t *TaskContext) StatUp(size int64, duration time.Duration) {
	t.statChan <- 1
	defer func() {
		<-t.statChan
	}()
	t.byteUp = t.byteUp + size
	t.timeUp = t.timeUp + duration
}

func (t *TaskContext) UpdateCurrentConn(n int) {
	t.statChan <- 1
	defer func() {
		<-t.statChan
	}()
	t.parallelism = t.parallelism + n
}

func (t *TaskContext) ImageProgressBegin(total int64) {
	t.statChan <- 1
	defer func() { <-t.statChan }()
	t.imgTotal += total
}

func (t *TaskContext) ImageProgressAdd(bytes int64) {
	t.statChan <- 1
	defer func() { <-t.statChan }()
	t.imgDone += bytes
}

func (t *TaskContext) ImageProgressEnd(total, done int64) {
	t.statChan <- 1
	defer func() { <-t.statChan }()
	t.imgTotal -= total
	t.imgDone -= done
}

func (t *TaskContext) IncrDoneTask() {
	t.statChan <- 1
	defer func() { <-t.statChan }()
	t.doneTask++
}

func (t *TaskContext) TaskProgressText() string {
	t.statChan <- 1
	defer func() { <-t.statChan }()
	return I18n.Sprintf("%v/%v  failed:%v", t.doneTask, t.totalTask, t.failedTask)
}

func (t *TaskContext) SpeedText() string {
	t.statChan <- 1
	defer func() { <-t.statChan }()
	down := FormatByteSize(int64(float64(t.byteDown) / (float64(t.timeDown) / float64(time.Second))))
	up := FormatByteSize(int64(float64(t.byteUp) / (float64(t.timeUp) / float64(time.Second))))
	return I18n.Sprintf("v%s/s ^%s/s", down, up)
}

func (t *TaskContext) TotalText() string {
	t.statChan <- 1
	defer func() { <-t.statChan }()
	return I18n.Sprintf("v%s ^%s", FormatByteSize(t.byteDown), FormatByteSize(t.byteUp))
}

func (t *TaskContext) ElapsedText() string {
	var totalSec int64
	if t.secStart > 0 {
		if t.secEnd > 0 {
			totalSec = t.secEnd - t.secStart
		} else {
			totalSec = time.Now().Unix() - t.secStart
		}
	}
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	s := totalSec % 60
	return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
}

func (t *TaskContext) ImagePercent() (done, total int64) {
	t.statChan <- 1
	defer func() { <-t.statChan }()
	return t.imgDone, t.imgTotal
}

func (t *TaskContext) BatchProgress() (value, max int) {
	t.statChan <- 1
	defer func() { <-t.statChan }()
	return t.doneTask, t.totalTask
}

func (t *TaskContext) NotifyText() string {
	return I18n.Sprintf("Tasks: %v\nSpeed: %v\nTotal: %v\nTime: %v",
		t.TaskProgressText(), t.SpeedText(), t.TotalText(), t.ElapsedText())
}

func (t *TaskContext) Reset() {
	t.byteDown = 0
	t.byteUp = 0
	t.timeDown = 1
	t.timeUp = 1
	t.secStart = 0
	t.secEnd = 0
	t.parallelism = 0
	t.failedTask = 0
	t.invalidTask = 0
	t.totalTask = 0
	t.waitTask = 0
	t.doneTask = 0
	t.imgTotal = 0
	t.imgDone = 0
	t.CompMeta = nil
	t.SingleWriter = nil
	t.SquashfsTar = nil
	t.Context, t.CancelFunc = context.WithCancel(context.Background())
}

func (t *TaskContext) CreateCompressionMetadata(compressor string) error {
	var err error
	t.CompMeta, err = NewCompressionMetadata(compressor)
	return err
}

// CreateSingleWriter creates the shared data file used when singlefile is on.
func (t *TaskContext) CreateSingleWriter(pathname string, filename string, compression string) error {
	if CONF.DockerFile {
		filename = filename + "_docker"
	}
	tarName := filename + ".tar"
	t.Info(I18n.Sprintf("Create data file: %s", tarName))
	t.CompMeta.AddDatafile(tarName, 0)
	w, err := NewSingleFileWriter(t, filepath.Join(pathname, tarName), compression)
	if err != nil {
		return err
	}
	t.SingleWriter = w
	return nil
}

// CreateSquashfsTar creates the shared squashfs staging directory used when
// singlefile is on.
func (t *TaskContext) CreateSquashfsTar(tempPath string, workPath string) error {
	w, err := NewSquashfsTar(tempPath, workPath, "")
	if err != nil {
		return err
	}
	t.SquashfsTar = w
	return nil
}

// AppendSquashfs serializes writes into the shared squashfs staging directory.
func (t *TaskContext) AppendSquashfs(blobName string, size int64, reader io.ReadCloser) error {
	t.squashfsLock.Lock()
	defer t.squashfsLock.Unlock()
	return t.SquashfsTar.AppendFileStream(blobName, size, reader)
}

func (t *TaskContext) UpdateFailedTask(n int) {
	t.failedTask = n
}

func (t *TaskContext) UpdateInvalidTask(n int) {
	t.invalidTask = n
}

func (t *TaskContext) UpdateWaitTask(n int) {
	t.waitTask = n
}

func (t *TaskContext) UpdateTotalTask(n int) {
	t.totalTask = n
}

func (t *TaskContext) GetTotalTask() int {
	return t.totalTask
}

func (t *TaskContext) Cancel() bool {
	return t.Context.Err() != nil
}

func (t *TaskContext) UpdateSecStart(n int64) {
	t.secStart = n
}

func (t *TaskContext) UpdateSecEnd(n int64) {
	t.secEnd = n
}

func (t *TaskContext) GetStatus() string {
	var totalSec int64 = 0
	if t.secStart > 0 {
		if t.secEnd > 0 {
			totalSec = t.secEnd - t.secStart
		} else {
			totalSec = time.Now().Unix() - t.secStart
		}
	}
	return fmt.Sprint(I18n.Sprintf("Invalid:%v All:%v OK:%v Err:%v Doing:%v Speed:v%s/s ^%s/s Total:v%s ^%s Time:%s",
		t.invalidTask, t.totalTask, t.totalTask-t.waitTask-t.failedTask-t.parallelism, t.failedTask,
		t.parallelism, FormatByteSize(int64(float64(t.byteDown)/(float64(t.timeDown)/float64(time.Second)))), FormatByteSize(int64(float64(t.byteUp)/(float64(t.timeUp)/float64(time.Second)))), FormatByteSize(t.byteDown), FormatByteSize(t.byteUp), FormatSeconds(totalSec)))
}
