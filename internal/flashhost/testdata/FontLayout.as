package {
    import flash.display.Sprite;
    import flash.events.Event;
    import flash.filters.GlowFilter;
    import flash.system.fscommand;
    import flash.text.TextField;
    import flash.text.TextFormat;

    // Offline OCX fixture. Rebuild with ASC -AS3 -strict, playerglobal ABC
    // imports and -swf FontLayout,1000,600 FontLayout.as.
    public class FontLayout extends Sprite {
        private var fields:Array = [];
        private var frame:int = 0;
        private var changing:TextField;
        private var values:Array = ["1/2", "9999/9999", "99999/9999", "15623/21100",
            "999999/99999", "123456/123456", "1234567/1234567", "88888888/88888888",
            "888888888/888888888", "1234567890/1234567890"];

        private function label(x:int, y:int, w:int, h:int, s:String, size:int = 12,
                               bold:Boolean = true, wrap:Boolean = true, color:uint = 0xffedb0,
                               leading:int = 0, face:String = "宋体"):TextField {
            var t:TextField = new TextField();
            addChild(t);
            t.x = x;
            t.y = y;
            t.width = w;
            t.height = h;
            t.multiline = t.wordWrap = wrap;
            t.selectable = false;
            var f:TextFormat = new TextFormat(face, size, color, bold);
            f.align = "center";
            f.leading = leading;
            t.defaultTextFormat = f;
            t.filters = [new GlowFilter(0x3f250d, 1, 4, 4, 30)];
            t.text = s;
            fields.push(t);
            return t;
        }

        public function FontLayout() {
            graphics.beginFill(0x633926);
            graphics.drawRect(0, 0, 1000, 600);
            graphics.endFill();

            // One and three material slots. Plain squares stand in for 50x50 icons.
            for (var k:int = 0; k < 2; k++) {
                var x:int = 22 + k * 283;
                for (var i:int = 0; i < 3; i++) {
                    if (k == 0 && i != 1) continue;
                    var a:int = x + 79 * i;
                    graphics.beginFill(0xb17c4c);
                    graphics.drawRoundRect(a + 10, 16, 50, 50, 8, 8);
                    graphics.endFill();
                    label(a - 3, 68, 77, 32, k == 0 ? values[3] : [values[2], values[3], values[4]][i]);
                }
                label(x + 30, 87, 148, 24, k == 0 ? "成功率：100%" : "成功率：50%", 14, false, false, 0xff5252);
            }

            var y:int = 123;
            for each (var sz:int in [12, 14, 16]) {
                for each (var b:Boolean in [false, true]) {
                    label(14, y, 138, 24, "波光明亮的名字", sz, b, false);
                    label(155, y, 130, 24, "攻击 +12.75%", sz, b, false);
                    label(293, y, 120, 24, "Lv.99 DDT公会", sz, b, false);
                    label(418, y, 125, 24, "01:23:45", sz, b, false);
                    label(540, y, 140, 24, "-1234567890", sz, b, false);
                    label(678, y, 135, 24, "战斗力 98888", sz, b, false);
                    label(820, y, 158, 24, "任务进度 88/100", sz, b, false);
                    y += 38;
                }
            }
            label(20, 355, 195, 36, "这是多行说明，物品数量变化后仍要保留自然换行。", 12, false);
            label(240, 355, 170, 38, "任务介绍：请完成任务，获得奖励和经验值。", 14, true);
            label(445, 355, 185, 44, "聊天气泡，Hello！\n今天一起去冒险吧。", 16, false);
            label(648, 355, 295, 32, "", 14, true).htmlText =
                "消耗 <font color='#44ff44'>16888</font> 点券，剩余 <font color='#ff8866'>123</font> 次";

            for (i = 0; i < values.length; i++) label(16 + 97 * i, 420, 77, 32, values[i]);
            label(565, 25, 115, 18, "强化合成修炼", 12, false, false);
            label(680, 25, 130, 18, "确定  取消  页签", 12, true, false);
            label(820, 25, 145, 18, "宠物·战魂 Lv.88", 12, true, false);
            label(566, 60, 102, 18, "888888888888888", 12, true, false);
            label(693, 60, 100, 18, "999.99%", 12, true, false);
            label(805, 60, 154, 18, "经验 12345/67890", 12, true, false);

            // Fixed dimensions from other panels, with synthetic stress values.
            label(20, 480, 141, 21, "123456/789012", 14, true, false);
            label(172, 480, 41, 18, "99999", 12, true, false);
            label(230, 480, 137, 22, "星光公会·七号", 16, false, false);
            label(390, 480, 117, 21, "1234567890", 16, true, false);
            label(525, 480, 98, 22, "999999W", 18, true, false);
            label(650, 480, 130, 24, "Price +15.5%", 14, true, false, 0xffedb0, 0, "Arial");
            label(800, 480, 150, 24, "Defense -1.25", 14, false, false, 0xffedb0, 0, "_sans");
            label(16, 515, 224, 75, "这是道具效果的说明，消耗材料后可提升属性。每日首次操作可以获得额外经验，成功率与当前等级有关。请先确认材料数量。", 12, false, true, 0xffedb0, 2);
            label(258, 515, 384, 38, "活动排名会在比赛结束后更新，积分相同时，先完成任务的玩家排在前面。", 14, false, true, 0xffedb0, 5);
            label(670, 515, 135, 32, values[3], 12, true, false);
            changing = label(841, 515, 77, 32, values[0]);
            addEventListener(Event.ENTER_FRAME, report);
        }

        private function report(e:Event):void {
            if (frame++ % 2 != 0) return;
            changing.text = values[int(frame / 2) % 5];
            var rows:Array = [];
            for each (var t:TextField in fields) {
                // Query actual layout and visibility separately.
                var w:Number = t.textWidth;
                rows.push([t.numLines, t.getLineLength(0), t.textHeight, w, t.bottomScrollV,
                           t.maxScrollH, t.length].join("/"));
            }
            fscommand("font", rows.join(" "));
        }
    }
}
