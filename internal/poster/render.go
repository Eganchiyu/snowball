package poster

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// RenderInput holds everything needed to render Yuki's Daily Snowbell Poster PNG.
type RenderInput struct {
	PersonaName      string
	Title            string
	Summary          string
	Mood             string
	Keywords         []string
	IllustrationPath string // optional local PNG/JPG/WebP artwork drawn by Yuki
	Report           DayReport
	GeneratedAt      time.Time
}

// RenderPosterHTML builds Yuki's 960px editorial "初雪晚安日报" HTML with pure-Go SVG charts.
func RenderPosterHTML(in RenderInput) string {
	persona := strings.TrimSpace(in.PersonaName)
	if persona == "" {
		persona = "Yuki"
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = "初雪晚安手账 · 今日群聊纪念"
	}
	mood := strings.TrimSpace(in.Mood)
	if mood == "" && len(in.Report.Moods) > 0 {
		mood = in.Report.Moods[0]
	}
	if mood == "" {
		mood = "微甜雪夜"
	}
	now := in.GeneratedAt
	if now.IsZero() {
		now = time.Now()
	}
	dateLabel := in.Report.DateStr
	if dateLabel == "" {
		dateLabel = now.Format("2006-01-02")
	}
	groupLabel := in.Report.GroupID
	if strings.TrimSpace(in.Report.GroupName) != "" {
		groupLabel = in.Report.GroupName
	}
	if groupLabel == "" {
		groupLabel = "雪球小窝"
	}

	heroHTML := buildHeroHTML(in.IllustrationPath, title, dateLabel, mood)
	hourlySVG := buildHourlyCurveSVG(in.Report.HourlyCounts, in.Report.PeakHour, in.Report.PeakCount)
	speakersSVG := buildTopSpeakersSVG(in.Report.TopSpeakers)
	summaryHTML := formatSummaryParagraphs(in.Summary)
	tagsHTML := buildTagsHTML(in.Keywords, in.Report.DiaryTitles)
	peakLabel := "--"
	if in.Report.PeakCount > 0 {
		peakLabel = fmt.Sprintf("%02d:00", in.Report.PeakHour)
	}

	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<style>
  * { box-sizing: border-box; }
  html, body {
    margin: 0;
    padding: 0;
    width: 960px;
    background: #e4f2ff;
    -webkit-font-smoothing: antialiased;
    text-rendering: optimizeLegibility;
  }
  #yuki-poster {
    position: relative;
    width: 960px;
    padding: 34px 32px 34px;
    background:
      radial-gradient(circle at 90%% 5%%, rgba(165, 224, 255, 0.78) 0%%, rgba(186, 230, 253, 0.18) 32%%, transparent 56%%),
      radial-gradient(circle at 10%% 95%%, rgba(251, 207, 232, 0.68) 0%%, rgba(253, 219, 237, 0.16) 35%%, transparent 58%%),
      radial-gradient(rgba(125, 175, 232, 0.18) 1px, transparent 1px),
      linear-gradient(150deg, #dff0ff 0%%, #f3f7ff 48%%, #fff0f7 100%%);
    background-size: auto, auto, 20px 20px, auto;
    font-family: "Microsoft YaHei", "Noto Sans CJK SC", "WenQuanYi Zen Hei", system-ui, -apple-system, sans-serif;
    color: #1e293b;
    overflow: hidden;
  }
  .sheet {
    position: relative;
    background-color: #ffffff;
    background-image:
      linear-gradient(to right, rgba(147, 197, 253, 0.08) 1px, transparent 1px),
      linear-gradient(to bottom, rgba(147, 197, 253, 0.08) 1px, transparent 1px);
    background-size: 24px 24px;
    border-radius: 28px;
    border: 1.5px solid rgba(186, 224, 255, 0.9);
    box-shadow:
      inset 0 1px 0 rgba(255, 255, 255, 0.95),
      0 24px 52px rgba(72, 118, 184, 0.16),
      0 6px 16px rgba(244, 114, 182, 0.08);
    overflow: hidden;
  }
  .ribbon {
    height: 7px;
    width: 100%%;
    background: linear-gradient(90deg, #38bdf8 0%%, #818cf8 45%%, #f472b6 100%%);
  }
  .inner {
    padding: 28px 34px 28px;
  }
  .topbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding-bottom: 18px;
    margin-bottom: 20px;
    border-bottom: 1.5px dashed #d6e6f9;
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 12px;
  }
  .badge-icon {
    width: 42px;
    height: 42px;
    border-radius: 14px;
    background: linear-gradient(135deg, #e0f2fe 0%%, #fce7f3 100%%);
    border: 1.5px solid #bae6fd;
    display: flex;
    align-items: center;
    justify-content: center;
    font-size: 22px;
    color: #0284c7;
  }
  .brand-title {
    font-size: 20px;
    font-weight: 800;
    letter-spacing: 0.04em;
    color: #0f172a;
    line-height: 1.2;
  }
  .brand-sub {
    font-size: 13px;
    color: #64748b;
    letter-spacing: 0.06em;
    margin-top: 2px;
  }
  .meta-right {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  .pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 6px 14px;
    border-radius: 999px;
    font-size: 14px;
    font-weight: 700;
  }
  .pill-sky {
    background: #eff8ff;
    color: #0369a1;
    border: 1px solid #bae6fd;
  }
  .pill-pink {
    background: #fdf2f8;
    color: #be185d;
    border: 1px solid #fbcfe8;
  }

  /* Hero visual */
  .hero {
    position: relative;
    border-radius: 22px;
    overflow: hidden;
    margin-bottom: 22px;
    border: 1.5px solid #dbeafe;
    background: linear-gradient(135deg, #0f172a 0%%, #1e3a5f 55%%, #4a2545 100%%);
  }
  .hero-img {
    display: block;
    width: 100%%;
    max-height: 440px;
    object-fit: cover;
  }
  .hero-overlay {
    position: absolute;
    left: 0;
    right: 0;
    bottom: 0;
    padding: 28px 26px 20px;
    background: linear-gradient(180deg, rgba(15, 23, 42, 0) 0%%, rgba(15, 23, 42, 0.72) 55%%, rgba(15, 23, 42, 0.90) 100%%);
    color: #ffffff;
  }
  .hero-title {
    margin: 0;
    font-size: 28px;
    font-weight: 800;
    line-height: 1.3;
    text-shadow: 0 2px 10px rgba(0, 0, 0, 0.35);
  }
  .hero-sub {
    margin-top: 6px;
    font-size: 15px;
    color: #e2e8f0;
    display: flex;
    align-items: center;
    gap: 14px;
  }

  /* KPI Grid */
  .kpi-grid {
    display: grid;
    grid-template-columns: repeat(4, 1fr);
    gap: 14px;
    margin-bottom: 20px;
  }
  .kpi-card {
    padding: 15px 16px;
    border-radius: 18px;
    background: linear-gradient(160deg, #f8fbff 0%%, #ffffff 100%%);
    border: 1.5px solid #e0eefc;
    box-shadow: 0 4px 12px rgba(56, 189, 248, 0.06);
  }
  .kpi-card.pink {
    background: linear-gradient(160deg, #fff6fb 0%%, #ffffff 100%%);
    border-color: #fce7f3;
  }
  .kpi-label {
    font-size: 13px;
    font-weight: 600;
    color: #64748b;
    margin-bottom: 6px;
  }
  .kpi-val {
    font-size: 28px;
    font-weight: 800;
    color: #0f172a;
    line-height: 1.1;
  }
  .kpi-unit {
    font-size: 14px;
    font-weight: 600;
    color: #64748b;
    margin-left: 4px;
  }

  /* Charts Row */
  .charts-grid {
    display: grid;
    grid-template-columns: 1.32fr 1fr;
    gap: 16px;
    margin-bottom: 22px;
  }
  .panel {
    padding: 18px 20px 16px;
    border-radius: 20px;
    background: #fcfdff;
    border: 1.5px solid #e2eefb;
  }
  .panel-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 10px;
  }
  .panel-title {
    font-size: 16px;
    font-weight: 800;
    color: #1e293b;
  }
  .panel-note {
    font-size: 13px;
    color: #64748b;
  }

  /* Summary Diary Section */
  .diary-box {
    position: relative;
    padding: 22px 26px;
    border-radius: 22px;
    background: linear-gradient(145deg, #f5faff 0%%, #fff7fb 100%%);
    border: 1.5px solid #d7e9fc;
    margin-bottom: 18px;
  }
  .diary-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 12px;
  }
  .diary-label {
    font-size: 17px;
    font-weight: 800;
    color: #0369a1;
  }
  .diary-body {
    font-size: 18px;
    line-height: 1.85;
    color: #1e293b;
  }
  .diary-body p {
    margin: 0 0 10px 0;
  }
  .diary-body p:last-child {
    margin-bottom: 0;
  }
  .tags-row {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    margin-top: 14px;
  }
  .tag-chip {
    display: inline-block;
    padding: 5px 12px;
    border-radius: 999px;
    font-size: 13px;
    font-weight: 700;
    background: #ffffff;
    color: #475569;
    border: 1px solid #cbd5e1;
  }
  .tag-chip.accent {
    background: #fdf2f8;
    color: #be185d;
    border-color: #fbcfe8;
  }

  .footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding-top: 14px;
    border-top: 1.5px dashed #d6e6f9;
    font-size: 13px;
    color: #64748b;
  }
  .footer strong {
    color: #0284c7;
  }
</style>
</head>
<body>
<article id="yuki-poster">
  <div class="sheet">
    <div class="ribbon"></div>
    <div class="inner">
      <header class="topbar">
        <div class="brand">
          <div class="badge-icon">❄</div>
          <div>
            <div class="brand-title">%s's DAILY POSTER</div>
            <div class="brand-sub">SNOWBELL STATIONERY · 群聊初雪日报</div>
          </div>
        </div>
        <div class="meta-right">
          <span class="pill pill-sky">群 · %s</span>
          <span class="pill pill-pink">心情 · %s</span>
        </div>
      </header>

      %s

      <section class="kpi-grid">
        <div class="kpi-card">
          <div class="kpi-label">今日消息总量</div>
          <div class="kpi-val">%d<span class="kpi-unit">条</span></div>
        </div>
        <div class="kpi-card pink">
          <div class="kpi-label">活跃参与人数</div>
          <div class="kpi-val">%d<span class="kpi-unit">人</span></div>
        </div>
        <div class="kpi-card">
          <div class="kpi-label">最热闹时段</div>
          <div class="kpi-val">%s<span class="kpi-unit">%d条</span></div>
        </div>
        <div class="kpi-card pink">
          <div class="kpi-label">图文 / 表情互动</div>
          <div class="kpi-val">%d<span class="kpi-unit">次</span></div>
        </div>
      </section>

      <section class="charts-grid">
        <div class="panel">
          <div class="panel-head">
            <span class="panel-title">24 小时活跃脉搏</span>
            <span class="panel-note">按小时消息分布</span>
          </div>
          %s
        </div>
        <div class="panel">
          <div class="panel-head">
            <span class="panel-title">今日活跃榜 Top 5</span>
            <span class="panel-note">发言条数</span>
          </div>
          %s
        </div>
      </section>

      <section class="diary-box">
        <div class="diary-head">
          <span class="diary-label">❄ %s 的今日晚安小记</span>
          <span class="panel-note">基于今日 %d 则当群日记整理</span>
        </div>
        <div class="diary-body">%s</div>
        %s
      </section>

      <footer class="footer">
        <span><strong>Snowball</strong> · Pure-Go Analytics &amp; Yuki Diary Poster</span>
        <span>%s · 生成于 %s</span>
      </footer>
    </div>
  </div>
</article>
</body>
</html>`,
		html.EscapeString(strings.ToUpper(persona)),
		html.EscapeString(groupLabel),
		html.EscapeString(mood),
		heroHTML,
		in.Report.TotalMessages,
		in.Report.ActiveMembers,
		html.EscapeString(peakLabel),
		in.Report.PeakCount,
		in.Report.MediaCount,
		hourlySVG,
		speakersSVG,
		html.EscapeString(persona),
		len(in.Report.Diaries),
		summaryHTML,
		tagsHTML,
		html.EscapeString(dateLabel),
		html.EscapeString(now.Format("15:04")),
	)
}

func buildHeroHTML(illustrationPath, title, dateLabel, mood string) string {
	escTitle := html.EscapeString(title)
	escDate := html.EscapeString(dateLabel)
	escMood := html.EscapeString(mood)

	if p := strings.TrimSpace(illustrationPath); p != "" {
		if raw, err := os.ReadFile(p); err == nil && len(raw) > 0 {
			mime := http.DetectContentType(raw)
			if !strings.HasPrefix(mime, "image/") {
				mime = "image/png"
			}
			uri := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw)
			return fmt.Sprintf(`<section class="hero">
        <img class="hero-img" src="%s" alt="Yuki illustration"/>
        <div class="hero-overlay">
          <h1 class="hero-title">%s</h1>
          <div class="hero-sub"><span>❄ %s</span><span>·</span><span>今日氛围：%s</span></div>
        </div>
      </section>`, uri, escTitle, escDate, escMood)
		}
	}

	// Fallback pure-SVG starry winter-sky hero when no external illustration is provided.
	return fmt.Sprintf(`<section class="hero" style="height:210px;">
        <svg viewBox="0 0 892 210" width="892" height="210" xmlns="http://www.w3.org/2000/svg" style="display:block;width:100%%;height:100%%;">
          <defs>
            <linearGradient id="sky" x1="0" y1="0" x2="1" y2="1">
              <stop offset="0%%" stop-color="#172554"/>
              <stop offset="52%%" stop-color="#1d4ed8"/>
              <stop offset="100%%" stop-color="#be185d"/>
            </linearGradient>
            <radialGradient id="moonGlow" cx="82%%" cy="28%%" r="32%%">
              <stop offset="0%%" stop-color="#fef9c3" stop-opacity="0.9"/>
              <stop offset="45%%" stop-color="#bae6fd" stop-opacity="0.28"/>
              <stop offset="100%%" stop-color="#172554" stop-opacity="0"/>
            </radialGradient>
          </defs>
          <rect width="892" height="210" fill="url(#sky)"/>
          <rect width="892" height="210" fill="url(#moonGlow)"/>
          <circle cx="738" cy="56" r="24" fill="#fef9c3" opacity="0.92"/>
          <circle cx="748" cy="50" r="20" fill="#1e3a8a" opacity="0.88"/>
          <g fill="#ffffff" opacity="0.82">
            <circle cx="96" cy="42" r="2.4"/><circle cx="182" cy="70" r="1.8"/><circle cx="290" cy="36" r="2.2"/>
            <circle cx="420" cy="52" r="1.6"/><circle cx="548" cy="34" r="2.5"/><circle cx="640" cy="78" r="1.9"/>
            <circle cx="818" cy="110" r="2.1"/><circle cx="132" cy="116" r="1.5"/>
          </g>
          <path d="M0 170 Q220 128 450 158 T892 142 L892 210 L0 210 Z" fill="#ffffff" opacity="0.12"/>
        </svg>
        <div class="hero-overlay">
          <h1 class="hero-title">%s</h1>
          <div class="hero-sub"><span>❄ %s</span><span>·</span><span>今日氛围：%s</span></div>
        </div>
      </section>`, escTitle, escDate, escMood)
}

func buildHourlyCurveSVG(counts [24]int, peakHour, peakCount int) string {
	const (
		w, h = 440.0, 176.0
		padL = 28.0
		padR = 14.0
		padT = 22.0
		padB = 28.0
	)
	plotW := w - padL - padR
	plotH := h - padT - padB
	maxVal := peakCount
	if maxVal < 4 {
		maxVal = 4
	}

	type pt struct{ x, y float64 }
	pts := make([]pt, 24)
	for i := 0; i < 24; i++ {
		x := padL + (float64(i)/23.0)*plotW
		y := padT + plotH - (float64(counts[i])/float64(maxVal))*plotH
		pts[i] = pt{x: x, y: y}
	}

	var linePath strings.Builder
	for i, p := range pts {
		if i == 0 {
			linePath.WriteString(fmt.Sprintf("M%.1f,%.1f", p.x, p.y))
		} else {
			prev := pts[i-1]
			midX := (prev.x + p.x) / 2.0
			linePath.WriteString(fmt.Sprintf(" C%.1f,%.1f %.1f,%.1f %.1f,%.1f", midX, prev.y, midX, p.y, p.x, p.y))
		}
	}
	baseY := padT + plotH
	areaPath := fmt.Sprintf("%s L%.1f,%.1f L%.1f,%.1f Z", linePath.String(), pts[23].x, baseY, pts[0].x, baseY)

	var grid strings.Builder
	for _, frac := range []float64{0, 0.5, 1.0} {
		gy := padT + plotH*(1.0-frac)
		grid.WriteString(fmt.Sprintf(`<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#e2e8f0" stroke-dasharray="3 3" stroke-width="1"/>`, padL, gy, w-padR, gy))
	}
	for _, hr := range []int{0, 6, 12, 18, 23} {
		lx := pts[hr].x
		grid.WriteString(fmt.Sprintf(`<text x="%.1f" y="%.1f" text-anchor="middle" font-size="11" fill="#64748b">%02d</text>`, lx, h-8, hr))
	}

	peakMarker := ""
	if peakCount > 0 && peakHour >= 0 && peakHour < 24 {
		pp := pts[peakHour]
		labelX := pp.x
		if labelX < padL+34 {
			labelX = padL + 34
		}
		if labelX > w-padR-34 {
			labelX = w - padR - 34
		}
		peakMarker = fmt.Sprintf(
			`<circle cx="%.1f" cy="%.1f" r="5" fill="#f472b6" stroke="#ffffff" stroke-width="2"/>`+
				`<text x="%.1f" y="%.1f" text-anchor="middle" font-size="11.5" font-weight="700" fill="#be185d">%02d点 · %d条</text>`,
			pp.x, pp.y, labelX, pp.y-9, peakHour, peakCount,
		)
	}

	return fmt.Sprintf(`<svg viewBox="0 0 440 176" width="100%%" height="176" xmlns="http://www.w3.org/2000/svg">
  <defs>
    <linearGradient id="pulseFill" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%%" stop-color="#38bdf8" stop-opacity="0.38"/>
      <stop offset="100%%" stop-color="#f9a8d4" stop-opacity="0.03"/>
    </linearGradient>
    <linearGradient id="pulseStroke" x1="0" y1="0" x2="1" y2="0">
      <stop offset="0%%" stop-color="#38bdf8"/>
      <stop offset="55%%" stop-color="#818cf8"/>
      <stop offset="100%%" stop-color="#f472b6"/>
    </linearGradient>
  </defs>
  %s
  <path d="%s" fill="url(#pulseFill)"/>
  <path d="%s" fill="none" stroke="url(#pulseStroke)" stroke-width="2.8" stroke-linecap="round" stroke-linejoin="round"/>
  %s
</svg>`, grid.String(), areaPath, linePath.String(), peakMarker)
}

func buildTopSpeakersSVG(speakers []SpeakerStat) string {
	if len(speakers) == 0 {
		return `<svg viewBox="0 0 320 176" width="100%" height="176" xmlns="http://www.w3.org/2000/svg">
  <text x="160" y="92" text-anchor="middle" font-size="14" fill="#94a3b8">今天还没有发言记录呀</text>
</svg>`
	}
	maxCnt := speakers[0].Count
	if maxCnt <= 0 {
		maxCnt = 1
	}

	var rows strings.Builder
	rowH := 32.0
	startY := 14.0
	barX := 96.0
	maxBarW := 168.0

	for i, sp := range speakers {
		y := startY + float64(i)*rowH
		name := sp.Name
		if rs := []rune(name); len(rs) > 7 {
			name = string(rs[:6]) + "…"
		}
		barW := (float64(sp.Count) / float64(maxCnt)) * maxBarW
		if barW < 10 {
			barW = 10
		}
		fill := "url(#barSky)"
		if i == 0 {
			fill = "url(#barPink)"
		}
		rows.WriteString(fmt.Sprintf(
			`<text x="88" y="%.1f" text-anchor="end" font-size="13" font-weight="700" fill="#334155">%s</text>`+
				`<rect x="%.1f" y="%.1f" width="%.1f" height="16" rx="8" fill="#f1f5f9"/>`+
				`<rect x="%.1f" y="%.1f" width="%.1f" height="16" rx="8" fill="%s"/>`+
				`<text x="%.1f" y="%.1f" font-size="12.5" font-weight="700" fill="#475569">%d</text>`,
			y+13, html.EscapeString(name),
			barX, y, maxBarW,
			barX, y, barW, fill,
			barX+maxBarW+8, y+13, sp.Count,
		))
	}

	return fmt.Sprintf(`<svg viewBox="0 0 320 176" width="100%%" height="176" xmlns="http://www.w3.org/2000/svg">
  <defs>
    <linearGradient id="barPink" x1="0" y1="0" x2="1" y2="0">
      <stop offset="0%%" stop-color="#f472b6"/>
      <stop offset="100%%" stop-color="#fb7185"/>
    </linearGradient>
    <linearGradient id="barSky" x1="0" y1="0" x2="1" y2="0">
      <stop offset="0%%" stop-color="#38bdf8"/>
      <stop offset="100%%" stop-color="#818cf8"/>
    </linearGradient>
  </defs>
  %s
</svg>`, rows.String())
}

func formatSummaryParagraphs(summary string) string {
	s := strings.TrimSpace(summary)
	if s == "" {
		return "<p>今天也在群里安静地陪大家度过了很棒的一天，晚安好梦～</p>"
	}
	var out strings.Builder
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out.WriteString("<p>" + html.EscapeString(line) + "</p>")
	}
	return out.String()
}

func buildTagsHTML(keywords, diaryTitles []string) string {
	var chips []string
	seen := make(map[string]bool)
	for _, kw := range keywords {
		kw = strings.TrimSpace(kw)
		if kw == "" || seen[kw] {
			continue
		}
		seen[kw] = true
		chips = append(chips, fmt.Sprintf(`<span class="tag-chip accent"># %s</span>`, html.EscapeString(kw)))
	}
	for _, dt := range diaryTitles {
		dt = strings.TrimSpace(dt)
		if dt == "" || seen[dt] {
			continue
		}
		seen[dt] = true
		chips = append(chips, fmt.Sprintf(`<span class="tag-chip">「%s」</span>`, html.EscapeString(dt)))
	}
	if len(chips) == 0 {
		return ""
	}
	return `<div class="tags-row">` + strings.Join(chips, "") + `</div>`
}

const playwrightPosterScript = `
import shutil
import sys
from pathlib import Path
from playwright.sync_api import sync_playwright

html_path, out_path = sys.argv[1], sys.argv[2]
launch_args = ["--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage"]

def launch_ephemeral(p):
    try:
        return p.chromium.launch(headless=True, args=launch_args)
    except Exception:
        for exe in ("/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser",
                    shutil.which("google-chrome"), shutil.which("chromium")):
            if exe and Path(exe).is_file():
                return p.chromium.launch(executable_path=exe, headless=True, args=launch_args)
        raise

with sync_playwright() as p:
    browser = launch_ephemeral(p)
    try:
        page = browser.new_page(viewport={"width": 960, "height": 800}, device_scale_factor=2)
        page.goto(Path(html_path).resolve().as_uri(), wait_until="load")
        poster = page.locator("#yuki-poster")
        poster.screenshot(path=out_path)
    finally:
        browser.close()
`

// RenderPosterPNG renders RenderInput to a crisp 2x PNG saved at outPath via ephemeral headless Chromium.
// It never touches the host user's Chrome instance.
func RenderPosterPNG(ctx context.Context, pythonOverride string, in RenderInput, outPath string) (string, error) {
	py := findPosterPython(pythonOverride)
	if py == "" {
		return "", fmt.Errorf("playwright python not available")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp("", "snowball-poster-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	htmlPath := filepath.Join(tmpDir, "poster.html")
	if err := os.WriteFile(htmlPath, []byte(RenderPosterHTML(in)), 0o644); err != nil {
		return "", err
	}

	renderCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(renderCtx, py, "-c", playwrightPosterScript, htmlPath, outPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("poster render failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	abs, err := filepath.Abs(outPath)
	if err != nil {
		return outPath, nil
	}
	return abs, nil
}

func findPosterPython(override string) string {
	candidates := []string{
		strings.TrimSpace(override),
		"/home/asumi/miniconda3/envs/yuki/bin/python",
		"python3",
		"python",
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if filepath.IsAbs(c) {
			if _, err := os.Stat(c); err == nil {
				return c
			}
			continue
		}
		if found, err := exec.LookPath(c); err == nil {
			return found
		}
	}
	return ""
}
