package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	weprint "github.com/huangzheng2016/weprintcloud"
)

func main() {
	account := flag.String("account", "", "WeWork 打印账号")
	password := flag.String("password", "", "WeWork 打印密码")
	file := flag.String("file", "", "要打印的文件路径（PDF/DOCX/PPT/图片）")
	copies := flag.Int("copies", 1, "打印份数")
	color := flag.Bool("color", false, "彩色打印（默认黑白）")
	duplex := flag.String("duplex", "none", "双面模式: none / long-edge / short-edge")
	paper := flag.String("paper", "A4", "纸张大小: A4 / A3 / Letter")
	landscape := flag.String("landscape", "auto", "横纵向: auto（从 PDF 自动识别）/ portrait（强制纵向）/ landscape（强制横向）")
	flag.Parse()

	client, _ := weprint.New()

	// 如果提供了账号密码，先登录
	if *account != "" && *password != "" {
		fmt.Printf("登录中（账号: %s）...\n", *account)
		if err := client.Login(*account, *password); err != nil {
			log.Fatal("登录失败:", err)
		}
		fmt.Println("登录成功，已保存到配置文件")
	}

	if client.Account == "" {
		fmt.Println("未登录，请用 -account 和 -password 参数登录")
		flag.Usage()
		os.Exit(1)
	}

	if *file == "" {
		fmt.Println("当前账号:", client.Account)
		fmt.Println("使用 -file 参数指定要打印的文件")
		return
	}

	duplexMode := weprint.DuplexNone
	switch *duplex {
	case "long-edge":
		duplexMode = weprint.DuplexLongEdge
	case "short-edge":
		duplexMode = weprint.DuplexShortEdge
	}

	colorMode := weprint.ColorGray
	if *color {
		colorMode = weprint.ColorRGB
	}

	orientation := weprint.LandscapeAuto
	switch *landscape {
	case "portrait":
		orientation = weprint.LandscapePortrait
	case "landscape":
		orientation = weprint.LandscapeLandscape
	}

	fmt.Printf("打印文件: %s\n", *file)
	resp, err := client.PrintFile(*file, func(j *weprint.PrintJob) {
		j.Copies = *copies
		j.Color = colorMode
		j.Duplex = duplexMode
		j.PaperSize = *paper
		j.Orientation = orientation
	})
	if err != nil {
		log.Fatal("打印失败:", err)
	}

	if resp.Code == 0 {
		fmt.Println("打印成功！")
	} else {
		fmt.Printf("打印失败: code=%d, msg=%s\n", resp.Code, resp.Msg)
	}
}
